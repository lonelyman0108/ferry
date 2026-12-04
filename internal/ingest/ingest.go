// Package ingest 处理手机端回传：校验、去重、按合并窗口归批，窗口关闭后定身份、生成新版本并发出事件。
package ingest

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"log/slog"
	"net/http"
	"sort"
	"strconv"
	"strings"
	"sync"
	"time"

	"gorm.io/gorm"
	"gorm.io/gorm/clause"

	"github.com/lonelyman0108/ferry/internal/events"
	"github.com/lonelyman0108/ferry/internal/probe"
	"github.com/lonelyman0108/ferry/internal/secret"
	"github.com/lonelyman0108/ferry/internal/source"
	"github.com/lonelyman0108/ferry/internal/store"
	"github.com/lonelyman0108/ferry/internal/validate"
)

// DefaultIdentity 是来源没有身份字段、或这批回传里没有身份字段时用的身份键。
const DefaultIdentity = "default"

// batchStuckAfter 之后还处于处理中的批次视为进程中途退出，退回待处理状态由后台重新认领。
const batchStuckAfter = 10 * time.Minute

// 回传结果，手机端据此决定通知内容。
const (
	ResultAccepted  = "accepted"
	ResultUnchanged = "unchanged"
	ResultRejected  = "rejected"
)

// ErrUnknownSource 表示来源不存在、已停用，或这个订阅看不到它。
var ErrUnknownSource = errors.New("来源不存在或不在该订阅范围内")

// ErrBatchNotFound 表示批次不存在。
var ErrBatchNotFound = errors.New("批次不存在")

// BadInputError 表示回传内容不合法（未声明的字段等）。
type BadInputError struct{ Msg string }

func (e *BadInputError) Error() string { return e.Msg }

// Service 处理回传。Now 可在测试里替换。
type Service struct {
	DB  *gorm.DB
	Box *secret.Box
	Bus *events.Bus
	Now func() time.Time
	// HTTP 用于主动探测；为 nil 时用默认客户端。
	HTTP *http.Client

	wakeMu  sync.Mutex
	wakeCh  chan struct{}
	extWake chan<- struct{}
}

// Wake 返回在有批次可立即处理时触发的非阻塞唤醒通道。
func (s *Service) Wake() <-chan struct{} {
	s.wakeMu.Lock()
	defer s.wakeMu.Unlock()
	if s.wakeCh == nil {
		s.wakeCh = make(chan struct{}, 1)
	}
	return s.wakeCh
}

// SetWake 注册外部唤醒通道，有批次可立即处理时做非阻塞发送。
func (s *Service) SetWake(ch chan<- struct{}) {
	s.wakeMu.Lock()
	s.extWake = ch
	s.wakeMu.Unlock()
}

func (s *Service) notifyWake() {
	s.wakeMu.Lock()
	ch := s.wakeCh
	ext := s.extWake
	s.wakeMu.Unlock()
	if ch != nil {
		select {
		case ch <- struct{}{}:
		default:
		}
	}
	if ext != nil {
		select {
		case ext <- struct{}{}:
		default:
		}
	}
}

// SyncInput 是一次回传的内容，格式见计划「回传协议」。
type SyncInput struct {
	Source  string            `json:"source"`
	Matcher string            `json:"matcher"`
	Fields  map[string]string `json:"fields"`
	SeenAt  int64             `json:"seen_at"`
}

// SyncResult 返回给手机端。Message 会出现在手机通知里，不含任何值。
type SyncResult struct {
	Result   string            `json:"result"`
	Message  string            `json:"message"`
	Rejected map[string]string `json:"rejected,omitempty"`
}

func valueAAD(fieldID uint) []byte {
	return []byte("fields/" + strconv.FormatUint(uint64(fieldID), 10) + "/value")
}

func (s *Service) mac(fieldID uint, value string) string {
	return s.Box.MAC([]byte(strconv.FormatUint(uint64(fieldID), 10) + "\x00" + value))
}

// Reveal 返回版本的明文值。
func (s *Service) Reveal(v store.Version) (string, error) { return RevealValue(s.Box, v) }

// RevealValue 用主密钥解出版本的明文值，推送时也要用。
func RevealValue(box *secret.Box, v store.Version) (string, error) {
	if !v.Sealed {
		return v.Value, nil
	}
	b, err := box.Open(v.Value, valueAAD(v.FieldID))
	return string(b), err
}

func visible(sub store.Subscription, key string) bool {
	if sub.AllSources {
		return true
	}
	var keys []string
	_ = json.Unmarshal([]byte(sub.SourceKeys), &keys)
	for _, k := range keys {
		if k == key {
			return true
		}
	}
	return false
}

// Sync 处理一次回传。
func (s *Service) Sync(ctx context.Context, sub store.Subscription, in SyncInput) (SyncResult, error) {
	src, err := source.LoadByKey(ctx, s.DB, in.Source)
	if errors.Is(err, source.ErrNotFound) || (err == nil && (!src.Enabled || !visible(sub, src.Key))) {
		return SyncResult{}, ErrUnknownSource
	}
	if err != nil {
		return SyncResult{}, err
	}
	if len(in.Fields) == 0 {
		return SyncResult{}, &BadInputError{"缺少字段"}
	}
	fields := map[string]store.Field{}
	for _, f := range src.Fields {
		fields[f.Key] = f
	}
	var unknown []string
	for k := range in.Fields {
		if _, ok := fields[k]; !ok {
			unknown = append(unknown, k)
		}
	}
	if len(unknown) > 0 {
		return SyncResult{}, &BadInputError{"字段未在来源中声明：" + strings.Join(unknown, "、")}
	}
	if in.Matcher != "" {
		found := false
		for _, m := range src.Matchers {
			found = found || m.Name == in.Matcher
		}
		if !found {
			return SyncResult{}, &BadInputError{"匹配规则不存在：" + in.Matcher}
		}
	}

	doc := source.FromModel(src)
	docFields := map[string]source.FieldDoc{}
	for _, f := range doc.Fields {
		docFields[f.Key] = f
	}
	now := s.Now()
	keys := make([]string, 0, len(in.Fields))
	for k := range in.Fields {
		keys = append(keys, k)
	}
	sort.Strings(keys)

	checks := make(map[string]validate.Result, len(in.Fields))
	hashes := make(map[string]string, len(in.Fields))
	for _, key := range keys {
		f := fields[key]
		hashes[key] = s.mac(f.ID, in.Fields[key])
		checks[key] = validate.Check(docFields[key], in.Fields[key], now)
	}
	incomingHint := ""
	if src.IdentityField != "" {
		if val, ok := in.Fields[src.IdentityField]; ok && checks[src.IdentityField].Err == nil {
			incomingHint = store.TruncateUTF8(val, 255)
		}
	}
	hasProbeIdentity := doc.Probe != nil && strings.TrimSpace(doc.Probe.Identity) != ""

	res := SyncResult{Rejected: map[string]string{}}
	var created int
	var batchID uint
	var idle bool
	var rejectedEvents []events.Event

	err = s.DB.WithContext(ctx).Transaction(func(tx *gorm.DB) error {
		batch, err := findOrCreateBatch(tx, src, sub.ID, incomingHint, now)
		if err != nil {
			return err
		}
		batchID = batch.ID

		var validKeys []string
		for _, key := range keys {
			f := fields[key]
			value := in.Fields[key]
			hash := hashes[key]
			check := checks[key]
			if check.Err != nil {
				res.Rejected[key] = check.Err.Error()
				// 同一个不合法的值一小时内只记一次，免得重复回传刷出一堆驳回记录。
				var n int64
				if err := tx.Model(&store.Version{}).Where("field_id = ? AND value_hash = ? AND status = ? AND created_at > ?", f.ID, hash, store.VersionRejected, now.Add(-time.Hour)).Count(&n).Error; err != nil {
					return err
				}
				if n > 0 {
					continue
				}
				v, err := s.newVersion(f, batch.ID, src.ID, value, hash, store.VersionRejected, check, now)
				if err != nil {
					return err
				}
				v.Reason = store.TruncateUTF8(check.Err.Error(), 255)
				if err := tx.Create(&v).Error; err != nil {
					return err
				}
				rejectedEvents = append(rejectedEvents, events.Event{
					Type: events.ValueRejected, At: now, SourceID: src.ID, SourceKey: src.Key, SourceName: src.Name,
					Fields: []string{key}, VersionIDs: []uint{v.ID}, Detail: v.Reason,
				})
				continue
			}
			validKeys = append(validKeys, key)
		}

		deduped := map[string]bool{}
		switch {
		case len(validKeys) == 0:
		case batch.HintIdentityKey != "" || (src.IdentityField == "" && !hasProbeIdentity):
			// 目标身份已确定（来自身份字段提示，或单身份来源）：严格限定在该身份与当前批次内去重。
			targetKey := batch.HintIdentityKey
			if targetKey == "" {
				targetKey = DefaultIdentity
			}
			var targetIdentID uint
			var ident store.Identity
			err := tx.Where(map[string]any{"source_id": src.ID, "key": targetKey}).First(&ident).Error
			if err == nil {
				targetIdentID = ident.ID
			} else if !errors.Is(err, gorm.ErrRecordNotFound) {
				return err
			}
			for _, key := range validKeys {
				f := fields[key]
				same, ok, err := findBatchDuplicate(tx, batch.ID, f.ID, hashes[key])
				if err != nil {
					return err
				}
				if !ok && targetIdentID != 0 {
					same, ok, err = findIdentityDuplicate(tx, targetIdentID, f.ID, hashes[key])
					if err != nil {
						return err
					}
				}
				if ok {
					if err := bumpSeen(tx, same, now); err != nil {
						return err
					}
					deduped[key] = true
				}
			}
		case src.IdentityField != "":
			// 配置了身份字段但本次与当前批次均尚未携带：优先按订阅上次身份去重；
			// 同一来源存在多个身份且处于合并窗口时，若该值尚未覆盖全部身份，则保留以便与其他账号的身份字段合并。
			lastIdentID, err := lastSubscriptionIdentityID(tx, src.ID, sub.ID, batch.ID)
			if err != nil {
				return err
			}
			var identCount int64
			if err := tx.Model(&store.Identity{}).Where("source_id = ?", src.ID).Count(&identCount).Error; err != nil {
				return err
			}
			for _, key := range validKeys {
				f := fields[key]
				same, ok, err := findBatchDuplicate(tx, batch.ID, f.ID, hashes[key])
				if err != nil {
					return err
				}
				if ok {
					if err := bumpSeen(tx, same, now); err != nil {
						return err
					}
					deduped[key] = true
					continue
				}
				if lastIdentID == 0 {
					continue
				}
				same, ok, err = findIdentityDuplicate(tx, lastIdentID, f.ID, hashes[key])
				if err != nil {
					return err
				}
				if !ok {
					continue
				}
				if identCount > 1 && src.MergeWindowSec > 0 {
					var haveCount int64
					if err := tx.Model(&store.Version{}).
						Where("source_id = ? AND field_id = ? AND value_hash = ? AND identity_id IS NOT NULL AND (current = ? OR status = ?)",
							src.ID, f.ID, hashes[key], true, store.VersionPendingReview).
						Distinct("identity_id").Count(&haveCount).Error; err != nil {
						return err
					}
					if haveCount < identCount {
						continue
					}
				}
				if err := bumpSeen(tx, same, now); err != nil {
					return err
				}
				deduped[key] = true
			}
		default:
			// 依赖主动探测确定身份：仅当本批没有待处理新值且本次全部合法字段命中同一身份时才整体去重。
			deduped, err = dedupProbeBatch(tx, src.ID, sub.ID, batch, fields, validKeys, hashes, src.MergeWindowSec, now)
			if err != nil {
				return err
			}
		}

		for _, key := range validKeys {
			if deduped[key] {
				continue
			}
			f := fields[key]
			v, err := s.newVersion(f, batch.ID, src.ID, in.Fields[key], hashes[key], store.VersionPending, checks[key], now)
			if err != nil {
				return err
			}
			if err := tx.Create(&v).Error; err != nil {
				return err
			}
			created++
		}
		if created > 0 {
			return nil
		}
		// 这次没有新值（全被驳回或都没变），批次里也没有在等的值：当场关掉，不留空批次等合并窗口结束。
		// 先把截止时间改成现在，之后的回传就不会再并进这个批次。
		var waiting int64
		if err := tx.Model(&store.Version{}).Where("batch_id = ? AND status = ?", batch.ID, store.VersionPending).Count(&waiting).Error; err != nil {
			return err
		}
		if waiting == 0 {
			idle = true
			return tx.Model(&batch).Update("closes_at", now).Error
		}
		return nil
	})
	if err != nil {
		return SyncResult{}, err
	}
	for _, e := range rejectedEvents {
		s.Bus.Publish(e)
	}

	// 被驳回的字段不算到齐，其余字段照常判断。
	arrived := map[string]bool{}
	var rejected []string
	for k := range in.Fields {
		if _, bad := res.Rejected[k]; bad {
			rejected = append(rejected, k)
		} else {
			arrived[k] = true
		}
	}
	sort.Strings(rejected)
	failed := ""
	if len(rejected) > 0 {
		failed = strings.Join(rejected, "、") + " 未通过校验"
	}

	// 有新值就算 accepted，手机端“变化时通知”才会提示；没通过的字段写在结果文字和 Rejected 里。
	switch {
	case created > 0:
		res.Result = ResultAccepted
		complete, err := s.batchComplete(ctx, src, batchID, arrived)
		if err != nil {
			return SyncResult{}, err
		}
		ready := src.MergeWindowSec == 0 || complete
		switch {
		case ready && doc.Probe != nil:
			// 配置了有效性检测时不阻塞同步请求，缩短窗口截止时间并立即唤醒后台执行检测。
			if src.MergeWindowSec > 0 {
				if err := s.DB.WithContext(ctx).Model(&store.Batch{}).
					Where("id = ? AND status = ?", batchID, store.BatchCollecting).
					Update("closes_at", now).Error; err != nil {
					return SyncResult{}, err
				}
			}
			s.notifyWake()
			res.Message = fmt.Sprintf("已接收 %d 个字段，正在检测有效性", created)
		case ready:
			res.Message = fmt.Sprintf("收到 %d 个新值", created)
			if _, err := s.processBatch(ctx, batchID); err != nil {
				return SyncResult{}, err
			}
		default:
			res.Message = fmt.Sprintf("收到 %d 个新值，%s后生效", created, humanDuration(src.MergeWindowSec))
		}
		if src.ReviewMode == source.ReviewManual {
			res.Message += "（待审核）"
		}
		if failed != "" {
			res.Message += "，" + failed
		}
	case failed != "":
		res.Result = ResultRejected
		res.Message = failed
		if len(arrived) > 0 {
			res.Message += "，其余值未变化"
		}
	default:
		res.Result = ResultUnchanged
		res.Message = "值未变化"
	}
	if idle {
		if _, err := s.processBatch(ctx, batchID); err != nil {
			return SyncResult{}, err
		}
	}
	if len(res.Rejected) == 0 {
		res.Rejected = nil
	}
	return res, nil
}

// batchComplete 判断来源声明的字段是否都已到齐：本批次里有新值，或这次回传带了它（值没变的也算）。
// 到齐了就不必等合并窗口结束。
func (s *Service) batchComplete(ctx context.Context, src store.Source, batchID uint, seen map[string]bool) (bool, error) {
	var ids []uint
	if err := s.DB.WithContext(ctx).Model(&store.Version{}).Where("batch_id = ? AND status <> ?", batchID, store.VersionRejected).
		Distinct().Pluck("field_id", &ids).Error; err != nil {
		return false, err
	}
	have := map[uint]bool{}
	for _, id := range ids {
		have[id] = true
	}
	for _, f := range src.Fields {
		if _, ok := seen[f.Key]; !ok && !have[f.ID] {
			return false, nil
		}
	}
	return true, nil
}

// ProcessNow 不等合并窗口结束，立即处理一个收集中的批次。批次已处理过时返回 false。
func (s *Service) ProcessNow(ctx context.Context, batchID uint) (bool, error) {
	err := s.DB.WithContext(ctx).First(&store.Batch{}, batchID).Error
	if errors.Is(err, gorm.ErrRecordNotFound) {
		return false, ErrBatchNotFound
	}
	if err != nil {
		return false, err
	}
	return s.processBatch(ctx, batchID)
}

func (s *Service) newVersion(f store.Field, batchID, sourceID uint, value, hash, status string, check validate.Result, now time.Time) (store.Version, error) {
	v := store.Version{
		BatchID: batchID, SourceID: sourceID, FieldID: f.ID, Value: value, ValueHash: hash,
		Status: status, ExpiresAt: check.ExpiresAt, SeenCount: 1, LastSeenAt: now,
		// 显式用服务的时钟，和去重查询里的时间来自同一个来源。
		CreatedAt: now,
	}
	if f.Sensitive {
		sealed, err := s.Box.Seal([]byte(value), valueAAD(f.ID))
		if err != nil {
			return v, err
		}
		v.Value, v.Sealed = sealed, true
	}
	return v, nil
}

func humanDuration(sec int) string {
	if sec < 60 {
		return fmt.Sprintf("%d 秒", sec)
	}
	return fmt.Sprintf("约 %d 分钟", (sec+59)/60)
}

func lockForUpdate(tx *gorm.DB) *gorm.DB {
	if name := tx.Dialector.Name(); name == "postgres" || name == "mysql" {
		return tx.Clauses(clause.Locking{Strength: "UPDATE"})
	}
	return tx
}

func findOrCreateBatch(tx *gorm.DB, src store.Source, subID uint, incomingHint string, now time.Time) (store.Batch, error) {
	openBatch := func() *gorm.DB {
		return lockForUpdate(tx).Where("source_id = ? AND subscription_id = ? AND status = ? AND closes_at > ?", src.ID, subID, store.BatchCollecting, now)
	}
	var batch store.Batch
	if incomingHint != "" {
		// 先复用同身份提示的收集批次，再复用尚未带身份提示的收集批次；不同身份的批次绝不混并。
		err := openBatch().Where("hint_identity_key = ?", incomingHint).Order("id DESC").First(&batch).Error
		if errors.Is(err, gorm.ErrRecordNotFound) {
			err = openBatch().Where("hint_identity_key = ? OR hint_identity_key IS NULL", "").Order("id DESC").First(&batch).Error
			if err == nil {
				batch.HintIdentityKey = incomingHint
				if err := tx.Model(&batch).Update("hint_identity_key", incomingHint).Error; err != nil {
					return batch, err
				}
				return batch, nil
			}
		}
		if err == nil {
			return batch, nil
		}
		if !errors.Is(err, gorm.ErrRecordNotFound) {
			return batch, err
		}
		batch = store.Batch{
			SourceID: src.ID, SubscriptionID: subID, HintIdentityKey: incomingHint,
			Status: store.BatchCollecting, ClosesAt: now.Add(time.Duration(src.MergeWindowSec) * time.Second), CreatedAt: now,
		}
		return batch, tx.Create(&batch).Error
	}

	err := openBatch().Order("id DESC").First(&batch).Error
	if err == nil {
		return batch, nil
	}
	if !errors.Is(err, gorm.ErrRecordNotFound) {
		return batch, err
	}
	batch = store.Batch{
		SourceID: src.ID, SubscriptionID: subID,
		Status: store.BatchCollecting, ClosesAt: now.Add(time.Duration(src.MergeWindowSec) * time.Second), CreatedAt: now,
	}
	return batch, tx.Create(&batch).Error
}

func findBatchDuplicate(tx *gorm.DB, batchID, fieldID uint, hash string) (store.Version, bool, error) {
	var same store.Version
	err := tx.Where("batch_id = ? AND field_id = ? AND value_hash = ? AND status <> ?", batchID, fieldID, hash, store.VersionRejected).
		Order("id DESC").First(&same).Error
	if errors.Is(err, gorm.ErrRecordNotFound) {
		return same, false, nil
	}
	return same, err == nil, err
}

func findIdentityDuplicate(tx *gorm.DB, identityID, fieldID uint, hash string) (store.Version, bool, error) {
	var same store.Version
	err := tx.Where("identity_id = ? AND field_id = ? AND value_hash = ? AND (current = ? OR status = ?)",
		identityID, fieldID, hash, true, store.VersionPendingReview).
		Order("id DESC").First(&same).Error
	if errors.Is(err, gorm.ErrRecordNotFound) {
		return same, false, nil
	}
	return same, err == nil, err
}

func bumpSeen(tx *gorm.DB, v store.Version, now time.Time) error {
	return tx.Model(&v).Updates(map[string]any{"seen_count": v.SeenCount + 1, "last_seen_at": now}).Error
}

func lastSubscriptionIdentityID(tx *gorm.DB, sourceID, subID, excludeBatchID uint) (uint, error) {
	var prev store.Batch
	err := tx.Where("source_id = ? AND subscription_id = ? AND status = ? AND identity_id IS NOT NULL AND id <> ?",
		sourceID, subID, store.BatchDone, excludeBatchID).
		Order("id DESC").First(&prev).Error
	if errors.Is(err, gorm.ErrRecordNotFound) {
		return 0, nil
	}
	if err != nil {
		return 0, err
	}
	return *prev.IdentityID, nil
}

func dedupProbeBatch(tx *gorm.DB, srcID, subID uint, batch store.Batch, fields map[string]store.Field, validKeys []string, hashes map[string]string, mergeWindowSec int, now time.Time) (map[string]bool, error) {
	deduped := map[string]bool{}
	var remaining []string
	for _, key := range validKeys {
		f := fields[key]
		same, ok, err := findBatchDuplicate(tx, batch.ID, f.ID, hashes[key])
		if err != nil {
			return nil, err
		}
		if ok {
			if err := bumpSeen(tx, same, now); err != nil {
				return nil, err
			}
			deduped[key] = true
			continue
		}
		remaining = append(remaining, key)
	}
	if len(remaining) == 0 {
		return deduped, nil
	}
	var waitingInBatch int64
	if err := tx.Model(&store.Version{}).Where("batch_id = ? AND status = ?", batch.ID, store.VersionPending).Count(&waitingInBatch).Error; err != nil {
		return nil, err
	}
	if waitingInBatch > 0 {
		return deduped, nil
	}

	matches := make([]map[uint]store.Version, len(remaining))
	for i, key := range remaining {
		var vs []store.Version
		if err := tx.Where("source_id = ? AND field_id = ? AND value_hash = ? AND identity_id IS NOT NULL AND (current = ? OR status = ?)",
			srcID, fields[key].ID, hashes[key], true, store.VersionPendingReview).Order("id DESC").Find(&vs).Error; err != nil {
			return nil, err
		}
		byIdent := map[uint]store.Version{}
		for _, v := range vs {
			if _, exists := byIdent[*v.IdentityID]; !exists {
				byIdent[*v.IdentityID] = v
			}
		}
		if len(byIdent) == 0 {
			return deduped, nil
		}
		matches[i] = byIdent
	}

	var common []uint
	for identID := range matches[0] {
		all := true
		for i := 1; i < len(matches); i++ {
			if _, ok := matches[i][identID]; !ok {
				all = false
				break
			}
		}
		if all {
			common = append(common, identID)
		}
	}
	if len(common) == 0 {
		return deduped, nil
	}
	sort.Slice(common, func(i, j int) bool { return common[i] > common[j] })

	lastIdentID, err := lastSubscriptionIdentityID(tx, srcID, subID, batch.ID)
	if err != nil {
		return nil, err
	}
	var identCount int64
	if err := tx.Model(&store.Identity{}).Where("source_id = ?", srcID).Count(&identCount).Error; err != nil {
		return nil, err
	}
	if len(remaining) == 1 && identCount > 1 && mergeWindowSec > 0 && int64(len(common)) < identCount {
		return deduped, nil
	}
	var chosen uint
	for _, id := range common {
		if id == lastIdentID {
			chosen = id
			break
		}
	}
	if chosen == 0 && (len(remaining) > 1 || identCount <= 1 || int64(len(common)) == identCount) {
		chosen = common[0]
	}
	if chosen == 0 {
		return deduped, nil
	}
	for i, key := range remaining {
		if err := bumpSeen(tx, matches[i][chosen], now); err != nil {
			return nil, err
		}
		deduped[key] = true
	}
	return deduped, nil
}

// ProcessDue 处理所有到期的批次，返回处理的个数。
func (s *Service) ProcessDue(ctx context.Context) (int, error) {
	db := s.DB.WithContext(ctx)
	now := s.Now()
	if err := db.Model(&store.Batch{}).
		Where("status = ? AND (processed_at IS NULL OR processed_at < ?)", store.BatchProcessing, now.Add(-batchStuckAfter)).
		Updates(map[string]any{"status": store.BatchCollecting, "processed_at": nil, "closes_at": now}).Error; err != nil {
		return 0, err
	}
	var ids []uint
	if err := db.Model(&store.Batch{}).Where("status = ? AND closes_at <= ?", store.BatchCollecting, now).Order("id").Pluck("id", &ids).Error; err != nil {
		return 0, err
	}
	n := 0
	for _, id := range ids {
		done, err := s.processBatch(ctx, id)
		if err != nil {
			return n, fmt.Errorf("处理批次 %d 失败：%w", id, err)
		}
		if done {
			n++
		}
	}
	return n, nil
}

// Run 每隔 interval 或收到即时唤醒信号时处理到期批次，直到 ctx 结束。
func (s *Service) Run(ctx context.Context, interval time.Duration) {
	t := time.NewTicker(interval)
	defer t.Stop()
	wake := s.Wake()
	for {
		select {
		case <-ctx.Done():
			return
		case <-wake:
			if _, err := s.ProcessDue(ctx); err != nil && !errors.Is(err, context.Canceled) {
				slog.Error("处理回传批次失败", "err", err)
			}
		case <-t.C:
			if _, err := s.ProcessDue(ctx); err != nil && !errors.Is(err, context.Canceled) {
				slog.Error("处理回传批次失败", "err", err)
			}
		}
	}
}

// processBatch 关闭一个批次：定身份，按需主动探测，再让待处理的版本生效、进入审核或被驳回。
//
// 分三步：先通过带条件的 UPDATE 原子认领批次（collecting -> processing），阻断新回传继续并入；
// 再读取版本、定身份并在事务外执行主动探测；最后在事务里把批次改为 done 并写入结果。
// 若中途失败，defer 会把仍处于 processing 的批次退回 collecting，防止永久卡住。
func (s *Service) processBatch(ctx context.Context, batchID uint) (bool, error) {
	db := s.DB.WithContext(ctx)
	claimAt := s.Now()
	claim := db.Model(&store.Batch{}).Where("id = ? AND status = ?", batchID, store.BatchCollecting).
		Updates(map[string]any{"status": store.BatchProcessing, "processed_at": claimAt})
	if claim.Error != nil {
		return false, claim.Error
	}
	if claim.RowsAffected == 0 {
		return false, nil
	}
	completed := false
	defer func() {
		if completed {
			return
		}
		revertCtx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
		defer cancel()
		_ = s.DB.WithContext(revertCtx).Model(&store.Batch{}).
			Where("id = ? AND status = ?", batchID, store.BatchProcessing).
			Updates(map[string]any{"status": store.BatchCollecting, "processed_at": nil, "closes_at": s.Now()}).Error
	}()

	var batch store.Batch
	if err := db.First(&batch, batchID).Error; err != nil {
		return false, err
	}
	var src store.Source
	if err := db.Preload("Fields").First(&src, batch.SourceID).Error; err != nil {
		return false, err
	}
	doc := source.FromModel(src)
	fieldKey := map[uint]string{}
	var identityFieldID uint
	for _, f := range src.Fields {
		fieldKey[f.ID] = f.Key
		if f.Key == src.IdentityField {
			identityFieldID = f.ID
		}
	}
	var versions []store.Version
	if err := db.Where("batch_id = ?", batch.ID).Order("id").Find(&versions).Error; err != nil {
		return false, err
	}
	identityKey, err := s.identityKey(db, src, doc, batch, versions, identityFieldID)
	if err != nil {
		return false, err
	}

	// 探测用的值：身份已有的当前值，加上这批的新值。
	verdict := probeVerdict{}
	hasPending := false
	for _, v := range versions {
		hasPending = hasPending || v.Status == store.VersionPending
	}
	if doc.Probe != nil && hasPending {
		values, err := s.mergedValues(db, src.ID, identityKey, versions, fieldKey)
		if err != nil {
			return false, err
		}
		r := probe.Run(ctx, s.HTTP, *doc.Probe, values)
		switch {
		case r.Err != nil:
			// 网络抖动不该丢掉可能有效的值，转人工审核。
			verdict.review, verdict.reason = true, store.TruncateUTF8("有效性检测失败："+r.Err.Error(), 255)
		case !r.OK:
			verdict.reject, verdict.reason = true, store.TruncateUTF8(r.Detail, 255)
		case r.Identity != "":
			identityKey = store.TruncateUTF8(r.Identity, 255)
			verdict.passed, verdict.detail = true, store.TruncateUTF8(r.Detail, 255)
		default:
			verdict.passed, verdict.detail = true, store.TruncateUTF8(r.Detail, 255)
		}
	}

	now := s.Now()
	var evs []events.Event
	claimed := false
	err = db.Transaction(func(tx *gorm.DB) error {
		res := tx.Model(&store.Batch{}).Where("id = ? AND status = ?", batch.ID, store.BatchProcessing).
			Updates(map[string]any{"status": store.BatchDone, "processed_at": now})
		if res.Error != nil || res.RowsAffected == 0 {
			return res.Error
		}
		claimed = true
		var ident store.Identity
		identCreated := false
		err := tx.Where(map[string]any{"source_id": src.ID, "key": identityKey}).First(&ident).Error
		if errors.Is(err, gorm.ErrRecordNotFound) {
			// 这批的值在回传时就全被驳回了：不为它新建身份，否则会多出一个没有任何有效值的空身份。
			// 驳回记录仍挂在批次上，回传列表里看得到。
			if !hasPending {
				return nil
			}
			ident = store.Identity{SourceID: src.ID, Key: identityKey, LastSeenAt: now, CreatedAt: now}
			if err := tx.Create(&ident).Error; err != nil {
				return err
			}
			identCreated = true
			evs = append(evs, events.Event{Type: events.IdentityNew, At: now, SourceID: src.ID, SourceKey: src.Key, SourceName: src.Name, IdentityID: ident.ID, IdentityKey: ident.Key})
		} else if err != nil {
			return err
		} else if err := tx.Model(&ident).Update("last_seen_at", now).Error; err != nil {
			return err
		}
		if err := tx.Model(&store.Batch{}).Where("id = ?", batch.ID).Update("identity_id", ident.ID).Error; err != nil {
			return err
		}
		if err := tx.Model(&store.Version{}).Where("batch_id = ?", batch.ID).Update("identity_id", ident.ID).Error; err != nil {
			return err
		}

		var updated, review, rejected []string
		var updatedIDs, reviewIDs, rejectedIDs []uint
		for _, v := range versions {
			if v.Status != store.VersionPending {
				continue
			}
			key := fieldKey[v.FieldID]
			if !verdict.reject && !identCreated {
				var same store.Version
				err := tx.Where("identity_id = ? AND field_id = ? AND value_hash = ? AND id <> ? AND (current = ? OR status = ?)",
					ident.ID, v.FieldID, v.ValueHash, v.ID, true, store.VersionPendingReview).
					Order("id DESC").First(&same).Error
				if err == nil {
					if err := bumpSeen(tx, same, now); err != nil {
						return err
					}
					if err := tx.Delete(&store.Version{}, v.ID).Error; err != nil {
						return err
					}
					continue
				}
				if !errors.Is(err, gorm.ErrRecordNotFound) {
					return err
				}
			}
			switch {
			case verdict.reject:
				if err := tx.Model(&store.Version{}).Where("id = ?", v.ID).Updates(map[string]any{"status": store.VersionRejected, "reason": verdict.reason}).Error; err != nil {
					return err
				}
				rejected, rejectedIDs = append(rejected, key), append(rejectedIDs, v.ID)
			case verdict.review || src.ReviewMode == source.ReviewManual:
				if err := tx.Model(&store.Version{}).Where("id = ?", v.ID).Updates(map[string]any{"status": store.VersionPendingReview, "reason": verdict.reason}).Error; err != nil {
					return err
				}
				review, reviewIDs = append(review, key), append(reviewIDs, v.ID)
			default:
				if err := activate(tx, v.ID, ident.ID, v.FieldID, now); err != nil {
					return err
				}
				updated, updatedIDs = append(updated, key), append(updatedIDs, v.ID)
			}
		}
		if len(updated) > 0 {
			var probeUpdates map[string]any
			if verdict.passed {
				probeUpdates = map[string]any{
					"probe_status":     store.ProbeStatusValid,
					"probe_checked_at": now,
					"probe_message":    verdict.detail,
				}
			} else if ident.ProbeStatus != "" {
				probeUpdates = map[string]any{
					"probe_status":     "",
					"probe_checked_at": nil,
					"probe_message":    "",
				}
			}
			if probeUpdates != nil {
				if err := tx.Model(&store.Identity{}).Where("id = ?", ident.ID).Updates(probeUpdates).Error; err != nil {
					return err
				}
			}
		}
		base := events.Event{At: now, SourceID: src.ID, SourceKey: src.Key, SourceName: src.Name, IdentityID: ident.ID, IdentityKey: ident.Key}
		for _, g := range []struct {
			typ    string
			fields []string
			ids    []uint
		}{{events.ValueUpdated, updated, updatedIDs}, {events.ValuePendingReview, review, reviewIDs}, {events.ValueRejected, rejected, rejectedIDs}} {
			if len(g.fields) > 0 {
				e := base
				e.Type, e.Fields, e.VersionIDs, e.Detail = g.typ, g.fields, g.ids, verdict.reason
				evs = append(evs, e)
			}
		}
		return nil
	})
	if err != nil {
		return false, err
	}
	completed = true
	for _, e := range evs {
		s.Bus.Publish(e)
	}
	return claimed, nil
}

type probeVerdict struct {
	reject, review, passed bool
	reason, detail         string
}

// mergedValues 返回探测用的完整取值：身份已有的当前值，被这批待处理的新值覆盖。
func (s *Service) mergedValues(db *gorm.DB, sourceID uint, identityKey string, versions []store.Version, fieldKey map[uint]string) (map[string]string, error) {
	values := map[string]string{}
	var ident store.Identity
	err := db.Where(map[string]any{"source_id": sourceID, "key": identityKey}).First(&ident).Error
	if err == nil {
		var cur []store.Version
		if err := db.Where("identity_id = ? AND current = ?", ident.ID, true).Find(&cur).Error; err != nil {
			return nil, err
		}
		for _, v := range cur {
			val, err := s.Reveal(v)
			if err != nil {
				return nil, err
			}
			values[fieldKey[v.FieldID]] = val
		}
	} else if !errors.Is(err, gorm.ErrRecordNotFound) {
		return nil, err
	}
	for _, v := range versions {
		if v.Status != store.VersionPending {
			continue
		}
		val, err := s.Reveal(v)
		if err != nil {
			return nil, err
		}
		values[fieldKey[v.FieldID]] = val
	}
	return values, nil
}

// activate 把版本设为合法的当前值，同一身份同一字段的其他版本取消当前。
func activate(tx *gorm.DB, versionID, identityID, fieldID uint, now time.Time) error {
	if err := tx.Model(&store.Version{}).Where("identity_id = ? AND field_id = ? AND current = ?", identityID, fieldID, true).Update("current", false).Error; err != nil {
		return err
	}
	return tx.Model(&store.Version{}).Where("id = ?", versionID).
		Updates(map[string]any{"status": store.VersionValid, "current": true, "activated_at": now}).Error
}

// identityKey 决定这批回传属于哪个身份：
// 来源有身份字段时，先看本批次里的身份字段值，再看批次上记录的身份提示；
// 都没有时（或来源依赖探测定身份时）先沿用同一订阅上一次的身份，都没有时用 default。
func (s *Service) identityKey(tx *gorm.DB, src store.Source, doc source.Doc, batch store.Batch, versions []store.Version, identityFieldID uint) (string, error) {
	hasProbeIdentity := doc.Probe != nil && strings.TrimSpace(doc.Probe.Identity) != ""
	if src.IdentityField == "" && !hasProbeIdentity {
		return DefaultIdentity, nil
	}
	if src.IdentityField != "" {
		for _, v := range versions {
			if v.FieldID == identityFieldID && v.Status != store.VersionRejected {
				val, err := s.Reveal(v)
				if err != nil {
					return "", err
				}
				return store.TruncateUTF8(val, 255), nil
			}
		}
		if batch.HintIdentityKey != "" {
			return store.TruncateUTF8(batch.HintIdentityKey, 255), nil
		}
	}
	var prev store.Batch
	err := tx.Where("source_id = ? AND subscription_id = ? AND status = ? AND identity_id IS NOT NULL AND id <> ?", batch.SourceID, batch.SubscriptionID, store.BatchDone, batch.ID).
		Order("id DESC").First(&prev).Error
	if err == nil {
		var ident store.Identity
		if err := tx.First(&ident, *prev.IdentityID).Error; err == nil {
			return ident.Key, nil
		}
	} else if !errors.Is(err, gorm.ErrRecordNotFound) {
		return "", err
	}
	return DefaultIdentity, nil
}
