package server

import (
	"encoding/base64"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/lonelyman0108/ferry/internal/auth"
	"github.com/lonelyman0108/ferry/internal/config"
	"github.com/lonelyman0108/ferry/internal/store"
)

func TestMaskDSN(t *testing.T) {
	cases := map[string]string{
		"postgres://u:secret@h:5432/db?sslmode=disable": "postgres://u:••••@h:5432/db?sslmode=disable",
		"u:secret@tcp(h:3306)/db?parseTime=True":        "u:••••@tcp(h:3306)/db?parseTime=True",
		"host=h user=u password=secret dbname=db":       "host=h user=u password=•••• dbname=db",
		"host=h password='with space' dbname=db":        "host=h password=•••• dbname=db",
		"/data/ferry.db":                                "/data/ferry.db",
		"postgres://h/db":                               "postgres://h/db",
	}
	for in, want := range cases {
		if got := maskDSN(in); got != want {
			t.Errorf("maskDSN(%q) = %q，期望 %q", in, got, want)
		}
	}
}

// 向导提交回填的打码连接串时换回原值；用户改过就用改后的。
func TestResolveMaskedDSN(t *testing.T) {
	cfg := &config.Config{Database: config.Database{Driver: config.DriverPostgres, DSN: "postgres://u:secret@h/db"}}
	h := newHarness(t, Options{Config: cfg})
	if got := h.srv.resolve(databaseInput{Driver: "postgres", DSN: "postgres://u:••••@h/db"}); got.DSN != "postgres://u:secret@h/db" {
		t.Errorf("没改时应换回原值，得到 %q", got.DSN)
	}
	if got := h.srv.resolve(databaseInput{Driver: "postgres", DSN: "postgres://u:new@h/db"}); got.DSN != "postgres://u:new@h/db" {
		t.Errorf("改过时应用新值，得到 %q", got.DSN)
	}
	if got := h.srv.resolve(databaseInput{Driver: "mysql", DSN: "postgres://u:••••@h/db"}); got.DSN != "postgres://u:••••@h/db" {
		t.Errorf("换了驱动就不算原值，得到 %q", got.DSN)
	}
}

// 环境变量给了数据库和主密钥、但没有管理员以外的配置文件：向导回填数据库，沿用主密钥，不把它写进文件。
func TestSetupWithPreset(t *testing.T) {
	dir := t.TempDir()
	dbPath := filepath.Join(dir, "ferry.db")
	key := base64.StdEncoding.EncodeToString(make([]byte, 32))
	cfg := &config.Config{
		Listen:    ":8080",
		Database:  config.Database{Driver: config.DriverSQLite, DSN: dbPath},
		MasterKey: key,
		Sources: config.Sources{
			Driver:    config.Source{From: config.SourceEnv, Env: "FERRY_DATABASE_URL"},
			DSN:       config.Source{From: config.SourceEnv, Env: "FERRY_DATABASE_URL"},
			MasterKey: config.Source{From: config.SourceEnv, Env: "FERRY_MASTER_KEY"},
		},
	}
	h := newHarness(t, Options{Config: cfg, ConfigPath: filepath.Join(dir, "ferry.yaml")})

	if code := h.do("GET", "/api/v1/setup/preset", nil, nil); code != 403 {
		t.Errorf("没有向导令牌时 = %d，期望 403", code)
	}
	var pre setupPreset
	if code := h.do("GET", "/api/v1/setup/preset", nil, &pre, setupTokenHeader, h.srv.SetupToken()); code != 200 {
		t.Fatalf("回填信息 = %d", code)
	}
	if pre.Driver != "sqlite" || pre.DSN != dbPath || !pre.MasterKey || pre.DSNFrom.Env != "FERRY_DATABASE_URL" || pre.MasterKeyFrom.From != config.SourceEnv {
		t.Errorf("回填信息 = %+v", pre)
	}

	code, res := h.setup(map[string]any{"database": map[string]string{"driver": pre.Driver, "dsn": pre.DSN}, "admin": admin("password123")})
	if code != 200 || res.MasterKey != "" {
		t.Fatalf("初始化 = %d %+v，主密钥来自环境变量时不应返回", code, res)
	}
	data, err := os.ReadFile(filepath.Join(dir, "ferry.yaml"))
	if err != nil {
		t.Fatal(err)
	}
	if strings.Contains(string(data), "master_key") || !strings.Contains(string(data), dbPath) {
		t.Errorf("配置文件应有数据库、不应有主密钥：\n%s", data)
	}
	if h.srv.cfg.MasterKey != key {
		t.Error("应沿用环境变量里的主密钥")
	}
	// 初始化完成后自动签发管理员会话 Cookie，无需再次登录即可访问 /auth/me。
	var me userView
	if code := h.do("GET", "/api/v1/auth/me", nil, &me); code != 200 || me.Username != "admin" {
		t.Errorf("初始化后应自动登录：code=%d me=%+v", code, me)
	}
}

// 目标数据库已存在管理员时，初始化接口返回 409，且不覆写磁盘上的配置文件，也不切换运行时状态。
func TestSetupExistingDBConflictDoesNotOverwriteConfig(t *testing.T) {
	dir := t.TempDir()
	dbPath := filepath.Join(dir, "existing.db")
	st, err := store.Open(config.Database{Driver: config.DriverSQLite, DSN: dbPath})
	if err != nil {
		t.Fatal(err)
	}
	if err := st.Migrate(); err != nil {
		_ = st.Close()
		t.Fatal(err)
	}
	hash, err := auth.HashPassword("password123")
	if err != nil {
		_ = st.Close()
		t.Fatal(err)
	}
	if err := st.DB.Create(&store.User{Username: "oldadmin", PasswordHash: hash}).Error; err != nil {
		_ = st.Close()
		t.Fatal(err)
	}
	_ = st.Close()

	cfgPath := filepath.Join(dir, "ferry.yaml")
	sentinel := "listen: \":8080\"\n# keep-intact\n"
	if err := os.WriteFile(cfgPath, []byte(sentinel), 0o600); err != nil {
		t.Fatal(err)
	}

	h := newHarness(t, Options{ConfigPath: cfgPath})
	origToken := h.srv.SetupToken()
	code, _ := h.setup(map[string]any{
		"database": map[string]string{"driver": "sqlite", "dsn": dbPath},
		"admin":    admin("newpassword123"),
	})
	if code != 409 {
		t.Fatalf("指向已有管理员的数据库应返回 409，实际 = %d", code)
	}
	gotCfg, err := os.ReadFile(cfgPath)
	if err != nil {
		t.Fatal(err)
	}
	if string(gotCfg) != sentinel {
		t.Errorf("409 冲突时不应覆写磁盘配置文件：\n%s", gotCfg)
	}
	if h.srv.store() != nil {
		t.Error("409 冲突时不应切换运行时数据库连接")
	}
	if h.srv.SetupToken() != origToken {
		t.Error("409 冲突时不应清空初始化令牌")
	}
}
