package server

import (
	"errors"
	"net/http"
	"strconv"
	"time"

	"gorm.io/gorm"

	"github.com/lonelyman0108/ferry/internal/ingest"
	"github.com/lonelyman0108/ferry/internal/store"
)

// batchView 是一个活跃中的批次：手机已经回传、正在合并窗口收集或后台处理中的值。
type batchView struct {
	ID               uint         `json:"id"`
	SourceID         uint         `json:"source_id"`
	SourceKey        string       `json:"source_key"`
	SourceName       string       `json:"source_name"`
	SubscriptionName string       `json:"subscription_name"`
	Status           string       `json:"status,omitempty"`
	CreatedAt        time.Time    `json:"created_at"`
	ClosesAt         time.Time    `json:"closes_at"`
	Values           []batchValue `json:"values"`
	// Missing 是来源声明了、但这一批还没收到的字段。
	Missing []string `json:"missing"`
}

type batchValue struct {
	versionView
	Name string `json:"name"`
}

// buildBatchViews 把一批活跃批次和对应的非驳回版本组装为视图，供 /batches 与 /sources/{id}/lane 共用。
func (s *Server) buildBatchViews(batches []store.Batch, versions []store.Version, srcByID map[uint]store.Source, subNameByID map[uint]string) ([]batchView, error) {
	byBatch := make(map[uint][]store.Version, len(batches))
	for _, v := range versions {
		byBatch[v.BatchID] = append(byBatch[v.BatchID], v)
	}
	out := make([]batchView, 0, len(batches))
	for _, b := range batches {
		src, ok := srcByID[b.SourceID]
		if !ok {
			continue
		}
		fieldByID := make(map[uint]store.Field, len(src.Fields))
		for _, f := range src.Fields {
			fieldByID[f.ID] = f
		}
		subName := subNameByID[b.SubscriptionID]
		if subName == "" {
			subName = "已删除的订阅"
		}
		v := batchView{
			ID:               b.ID,
			SourceID:         src.ID,
			SourceKey:        src.Key,
			SourceName:       src.Name,
			SubscriptionName: subName,
			Status:           b.Status,
			CreatedAt:        b.CreatedAt,
			ClosesAt:         b.ClosesAt,
			Values:           []batchValue{},
			Missing:          []string{},
		}
		got := map[uint]bool{}
		for _, ver := range byBatch[b.ID] {
			f, ok := fieldByID[ver.FieldID]
			if !ok {
				continue
			}
			vv, err := s.viewVersion(ver, f)
			if err != nil {
				return nil, err
			}
			v.Values = append(v.Values, batchValue{versionView: vv, Name: f.Name})
			got[f.ID] = true
		}
		for _, f := range src.Fields {
			if !got[f.ID] {
				v.Missing = append(v.Missing, f.Key)
			}
		}
		out = append(out, v)
	}
	return out, nil
}

func (s *Server) handleListBatches(w http.ResponseWriter, r *http.Request) {
	db := s.store().DB.WithContext(r.Context())
	var batches []store.Batch
	if err := db.Where("status IN ?", []string{store.BatchCollecting, store.BatchProcessing}).Order("id DESC").Find(&batches).Error; err != nil {
		s.internalError(w, r, err)
		return
	}
	if len(batches) == 0 {
		writeJSON(w, http.StatusOK, []batchView{})
		return
	}
	srcSet, subSet := map[uint]bool{}, map[uint]bool{}
	batchIDs := make([]uint, 0, len(batches))
	for _, b := range batches {
		batchIDs = append(batchIDs, b.ID)
		srcSet[b.SourceID] = true
		subSet[b.SubscriptionID] = true
	}
	srcIDs := make([]uint, 0, len(srcSet))
	for id := range srcSet {
		srcIDs = append(srcIDs, id)
	}
	subIDs := make([]uint, 0, len(subSet))
	for id := range subSet {
		subIDs = append(subIDs, id)
	}

	var srcs []store.Source
	if err := db.Preload("Fields", func(tx *gorm.DB) *gorm.DB { return tx.Order("position") }).Where("id IN ?", srcIDs).Find(&srcs).Error; err != nil {
		s.internalError(w, r, err)
		return
	}
	srcByID := make(map[uint]store.Source, len(srcs))
	for _, x := range srcs {
		srcByID[x.ID] = x
	}

	var subs []store.Subscription
	if err := db.Select("id", "name").Where("id IN ?", subIDs).Find(&subs).Error; err != nil {
		s.internalError(w, r, err)
		return
	}
	subNameByID := make(map[uint]string, len(subs))
	for _, m := range subs {
		subNameByID[m.ID] = m.Name
	}

	var vs []store.Version
	if err := db.Where("batch_id IN ? AND status <> ?", batchIDs, store.VersionRejected).Order("id").Find(&vs).Error; err != nil {
		s.internalError(w, r, err)
		return
	}
	out, err := s.buildBatchViews(batches, vs, srcByID, subNameByID)
	if err != nil {
		s.internalError(w, r, err)
		return
	}
	writeJSON(w, http.StatusOK, out)
}

func (s *Server) handleProcessBatch(w http.ResponseWriter, r *http.Request) {
	id, ok := idParam(r)
	if !ok {
		writeError(w, http.StatusBadRequest, "ID 不合法")
		return
	}
	svc, err := s.ingest()
	if err != nil {
		s.internalError(w, r, err)
		return
	}
	done, err := svc.ProcessNow(r.Context(), id)
	switch {
	case errors.Is(err, ingest.ErrBatchNotFound):
		writeError(w, http.StatusNotFound, err.Error())
		return
	case err != nil:
		s.internalError(w, r, err)
		return
	case !done:
		writeError(w, http.StatusConflict, "批次已处理")
		return
	}
	s.audit(r, identityFrom(r.Context()).actor(), "batch.process", "batch:"+strconv.FormatUint(uint64(id), 10), "")
	writeJSON(w, http.StatusOK, map[string]bool{"ok": true})
}
