package config_test

import (
	"errors"
	"os"
	"path/filepath"
	"testing"
	"time"

	"github.com/thadeu/ndb/internal/catalog"
	"github.com/thadeu/ndb/internal/config"
)

func write(t *testing.T, body string) string {
	t.Helper()

	path := filepath.Join(t.TempDir(), "ndb.yml")

	if err := os.WriteFile(path, []byte(body), 0o644); err != nil {
		t.Fatal(err)
	}

	return path
}

func TestLoadFull(t *testing.T) {
	path := write(t, `
data_dir: /var/lib/ndb
listen:
  unix: /run/ndb.sock
  tcp: 127.0.0.1:7070
memory_limit: 1GiB
write_buffer: 16MiB
column_cache: 128MiB
allow_implicit: true

collections:
  calls:
    path: /data/fsw-esl/calls/**/*.ndjson
    time: ts
    indexes: [status, dnis]
  outbox:
    write: engine
    durability: strict
    max_line_size: 2MiB
`)

	cfg, err := config.Load(path)
	if err != nil {
		t.Fatal(err)
	}

	if cfg.DataDir != "/var/lib/ndb" || cfg.Listen.TCP != "127.0.0.1:7070" || !cfg.AllowImplicit {
		t.Fatalf("got %+v", cfg)
	}

	if cfg.MemoryLimit != 1<<30 || cfg.WriteBuffer != 16<<20 || cfg.ColumnCache != 128<<20 {
		t.Fatalf("memory_limit = %d, write_buffer = %d, column_cache = %d", cfg.MemoryLimit, cfg.WriteBuffer, cfg.ColumnCache)
	}

	off, err := config.Load(write(t, "column_cache: off\n"))
	if err != nil || off.ColumnCache != -1 {
		t.Fatalf("column_cache: off = %d, %v", off.ColumnCache, err)
	}

	calls := cfg.Collections["calls"]

	if calls.Name != "calls" || len(calls.Indexes) != 2 {
		t.Fatalf("calls = %+v", calls)
	}

	if cfg.Collections["outbox"].MaxLineSize != 2<<20 {
		t.Fatalf("outbox = %+v", cfg.Collections["outbox"])
	}
}

func TestDefaults(t *testing.T) {
	t.Cleanup(config.SetUserHome(""))

	cfg, err := config.Load(write(t, "{}"))
	if err != nil {
		t.Fatal(err)
	}

	if cfg.DataDir != "/var/lib/ndb" || cfg.Listen.Unix != "/run/ndb/ndb.sock" {
		t.Fatalf("got %+v", cfg)
	}
}

func TestMissingFileIsNotAnError(t *testing.T) {
	cfg, err := config.Load(filepath.Join(t.TempDir(), "nope.yml"))
	if err != nil {
		t.Fatal(err)
	}

	if cfg.DataDir == "" {
		t.Fatal("defaults not applied")
	}
}

func TestUnknownKeyIsAnError(t *testing.T) {
	_, err := config.Load(write(t, "collections:\n  a:\n    indexs: [x]\n"))

	if !errors.Is(err, config.ErrInvalid) {
		t.Fatalf("typo not caught: %v", err)
	}
}

func TestApplyToCatalog(t *testing.T) {
	cfg, _ := config.Load(write(t, "collections:\n  logs:\n    path: /l/*.ndjson\n    retention: 30d\n"))

	cat, err := catalog.Open(filepath.Join(t.TempDir(), "catalog.bolt"), catalog.Options{})
	if err != nil {
		t.Fatal(err)
	}

	defer cat.Close()

	if err := cfg.Apply(cat); err != nil {
		t.Fatal(err)
	}

	def, ok := cat.Get("logs")

	if !ok || def.Write != catalog.Direct || def.Retention != "30d" || !def.OpsFromYAML {
		t.Fatalf("def=%+v ok=%v", def, ok)
	}
}

func TestGroupLimitIsASize(t *testing.T) {
	path := filepath.Join(t.TempDir(), "ndb.yml")

	if err := os.WriteFile(path, []byte("group_limit: 64MiB\n"), 0o644); err != nil {
		t.Fatal(err)
	}

	cfg, err := config.Load(path)
	if err != nil {
		t.Fatal(err)
	}

	if cfg.GroupLimit != 64<<20 {
		t.Fatalf("GroupLimit = %d", cfg.GroupLimit)
	}
}

func TestMaxLimitIs10000AndAtLeast1000(t *testing.T) {
	cfg, err := config.Load(write(t, "pitr: 1d\n"))
	if err != nil {
		t.Fatal(err)
	}

	if cfg.MaxLimit != 10000 {
		t.Fatalf("default MaxLimit = %d, want 10000", cfg.MaxLimit)
	}

	if cfg, err = config.Load(write(t, "max_limit: 50000\n")); err != nil || cfg.MaxLimit != 50000 {
		t.Fatalf("max_limit 50000: %d %v", cfg.MaxLimit, err)
	}

	if _, err := config.Load(write(t, "max_limit: 500\n")); err == nil {
		t.Fatal("max_limit 500 loaded, want an error: the SDKs page by 1000")
	}
}

func TestLoadTTLAndExpiresField(t *testing.T) {
	cfg, err := config.Load(write(t, "collections:\n  a:\n    time: at\n    ttl: 24h\n  b:\n    expires_field: expires_at\n"))
	if err != nil {
		t.Fatal(err)
	}

	if cfg.Collections["a"].TTL != "24h" || cfg.Collections["b"].ExpiresField != "expires_at" {
		t.Fatalf("collections: %+v", cfg.Collections)
	}
}

func TestBlobMaxSizeIsASize(t *testing.T) {
	cfg, err := config.Load(write(t, "blob_max_size: 256MiB\n"))
	if err != nil {
		t.Fatal(err)
	}

	if cfg.BlobMaxSize != 256<<20 {
		t.Fatalf("BlobMaxSize = %d", cfg.BlobMaxSize)
	}
}

func TestRelativePathsResolveAgainstTheConfigDir(t *testing.T) {
	path := write(t, `
data_dir: ./data
listen:
  unix: ./ndb.sock
collections:
  events:
    write: direct
    path: ./logs/*.ndjson
  other:
    write: direct
    path: /abs/*.ndjson
`)

	dir := filepath.Dir(path)

	cfg, err := config.Load(path)
	if err != nil {
		t.Fatal(err)
	}

	if cfg.DataDir != filepath.Join(dir, "data") || cfg.Listen.Unix != filepath.Join(dir, "ndb.sock") {
		t.Fatalf("got data_dir %q unix %q", cfg.DataDir, cfg.Listen.Unix)
	}

	if got := cfg.Collections["events"].Path; got != filepath.Join(dir, "logs", "*.ndjson") {
		t.Fatalf("events path = %q", got)
	}

	if got := cfg.Collections["other"].Path; got != "/abs/*.ndjson" {
		t.Fatalf("absolute path changed: %q", got)
	}
}

func TestDefaultsMatchTheImageAndTheUnit(t *testing.T) {
	t.Cleanup(config.SetUserHome(""))

	cfg, err := config.Load(filepath.Join(t.TempDir(), "missing.yml"))
	if err != nil {
		t.Fatal(err)
	}

	if cfg.Listen.Unix != "/run/ndb/ndb.sock" || cfg.Listen.UnixMode != 0o660 {
		t.Fatalf("got unix %q mode %o", cfg.Listen.Unix, cfg.Listen.UnixMode)
	}
}

func TestUnixModeFromTheFile(t *testing.T) {
	cfg, err := config.Load(write(t, "listen:\n  unix_mode: \"0600\"\n"))
	if err != nil {
		t.Fatal(err)
	}

	if cfg.Listen.UnixMode != 0o600 {
		t.Fatalf("mode %o", cfg.Listen.UnixMode)
	}

	if _, err := config.Load(write(t, "listen:\n  unix_mode: \"rw\"\n")); err == nil {
		t.Fatal("a bad unix_mode must fail")
	}
}

func TestFindPath(t *testing.T) {
	dir := t.TempDir()
	etc := filepath.Join(dir, "etc.yml")

	t.Chdir(dir)

	if got := config.FindPath("", etc); got != etc {
		t.Fatalf("no file anywhere: got %q, want the etc path %q", got, etc)
	}

	if err := os.WriteFile(filepath.Join(dir, "ndb.yml"), []byte("{}"), 0o600); err != nil {
		t.Fatal(err)
	}

	if got := config.FindPath("", etc); got != "ndb.yml" {
		t.Fatalf("local file: got %q", got)
	}

	t.Setenv("NDB_CONFIG", "/x/from-env.yml")

	if got := config.FindPath("", etc); got != "/x/from-env.yml" {
		t.Fatalf("env: got %q", got)
	}

	if got := config.FindPath("flag.yml", etc); got != "flag.yml" {
		t.Fatalf("flag: got %q", got)
	}
}

func TestLoadTokens(t *testing.T) {
	path := write(t, `
tokens:
  - name: esl
    file: tokens/esl.token
    write: [outbox, "calls*"]
  - name: dash
    file: /etc/ndb/dash.token
    read: ["calls*"]
`)

	cfg, err := config.Load(path)
	if err != nil {
		t.Fatal(err)
	}

	if len(cfg.Tokens) != 2 || cfg.Tokens[0].Name != "esl" || len(cfg.Tokens[0].Write) != 2 || cfg.Tokens[1].Read[0] != "calls*" {
		t.Fatalf("tokens = %+v", cfg.Tokens)
	}

	if want := filepath.Join(filepath.Dir(path), "tokens", "esl.token"); cfg.Tokens[0].File != want {
		t.Fatalf("file = %s, want %s (relative to ndb.yml)", cfg.Tokens[0].File, want)
	}

	for _, bad := range []string{
		"tokens:\n  - file: a\n    read: [x]\n",
		"tokens:\n  - name: a\n    read: [x]\n",
		"tokens:\n  - name: a\n    file: a\n",
		"tokens:\n  - name: a\n    file: a\n    read: [x]\n  - name: a\n    file: b\n    read: [y]\n",
		"tokens:\n  - name: a\n    file: a\n    read: [\"[\"]\n",
		"tokens:\n  - name: a\n    file: a\n    replicate: true\n    read: [x]\n",
	} {
		if _, err := config.Load(write(t, bad)); !errors.Is(err, config.ErrInvalid) {
			t.Fatalf("%q: err = %v, want ErrInvalid", bad, err)
		}
	}
}

func TestLoadReplicateTokenAndReplicaOf(t *testing.T) {
	path := write(t, `
replica_of: "tcp://:t@owner:7070/app"
tokens:
  - name: copies
    file: copies.token
    replicate: true
`)

	cfg, err := config.Load(path)
	if err != nil {
		t.Fatal(err)
	}

	if len(cfg.Tokens) != 1 || !cfg.Tokens[0].Replicate || cfg.ReplicaOf != "tcp://:t@owner:7070/app" {
		t.Fatalf("cfg = %+v %q", cfg.Tokens, cfg.ReplicaOf)
	}
}

func TestParseIdleClose(t *testing.T) {
	for in, want := range map[string]time.Duration{"": 10 * time.Minute, "off": 0, "2s": 2 * time.Second, "1d": 24 * time.Hour} {
		got, err := config.ParseIdleClose(in)
		if err != nil || got != want {
			t.Fatalf("ParseIdleClose(%q) = %s, %v; want %s", in, got, err, want)
		}
	}

	for _, in := range []string{"500ms", "soon"} {
		if _, err := config.ParseIdleClose(in); err == nil {
			t.Fatalf("ParseIdleClose(%q): want an error", in)
		}
	}
}

func TestDefaultsOfAUserInstall(t *testing.T) {
	t.Cleanup(config.SetUserHome("/home/ana"))

	cfg, err := config.Load(filepath.Join(t.TempDir(), "missing.yml"))
	if err != nil {
		t.Fatal(err)
	}

	if cfg.DataDir != "/home/ana/.ndb/data" || cfg.Listen.Unix != "/home/ana/.ndb/ndb.sock" || cfg.Listen.TCP != config.UserTCP {
		t.Fatalf("got %+v", cfg)
	}
}

func TestLogKeys(t *testing.T) {
	cfg, err := config.Load(write(t, "log_level: debug\nlog_format: json\nlog_body_max: 0\nslow_ms: 250\n"))

	if err != nil {
		t.Fatal(err)
	}

	if cfg.LogLevel != "debug" || cfg.LogFormat != "json" || cfg.LogBodyMax != 0 || cfg.LogSlowMs != 250 {
		t.Fatalf("log keys = %q %q %d %d", cfg.LogLevel, cfg.LogFormat, cfg.LogBodyMax, cfg.LogSlowMs)
	}

	def, err := config.Load(write(t, "{}"))

	if err != nil {
		t.Fatal(err)
	}

	if def.LogLevel != "info" || def.LogFormat != "text" || def.LogBodyMax != 2048 || def.LogSlowMs != 1000 {
		t.Fatalf("log defaults = %q %q %d %d", def.LogLevel, def.LogFormat, def.LogBodyMax, def.LogSlowMs)
	}

	for _, bad := range []string{"log_level: loud\n", "log_format: xml\n", "log_body_max: -1\n", "slow_ms: -5\n"} {
		if _, err := config.Load(write(t, bad)); !errors.Is(err, config.ErrInvalid) {
			t.Fatalf("%q: err = %v, want ErrInvalid", bad, err)
		}
	}
}

func TestSecurityDefaults(t *testing.T) {
	cfg, err := config.Load(write(t, "{}"))

	if err != nil {
		t.Fatal(err)
	}

	if len(cfg.CORSOrigins) != 0 || len(cfg.AllowedHosts) != 0 || cfg.TrustProxy || cfg.MaxConns != 0 || cfg.MaxWatches != 0 {
		t.Fatalf("got %+v", cfg)
	}

	if cfg.AuthFailures != 10 || cfg.AuthWindow != time.Minute || cfg.AuthLockout != 5*time.Minute {
		t.Fatalf("lockout = %d in %v for %v", cfg.AuthFailures, cfg.AuthWindow, cfg.AuthLockout)
	}
}

func TestSecurityKeys(t *testing.T) {
	cfg, err := config.Load(write(t, `
cors_origins: [https://app.example.com, "http://localhost:5173"]
allowed_hosts: [ndb.internal]
trust_proxy: true
auth_failures: 5
auth_window: 30s
auth_lockout: 1h
max_conns: 512
max_watches: 64
`))

	if err != nil {
		t.Fatal(err)
	}

	if len(cfg.CORSOrigins) != 2 || cfg.AllowedHosts[0] != "ndb.internal" || !cfg.TrustProxy {
		t.Fatalf("got %+v", cfg)
	}

	if cfg.AuthFailures != 5 || cfg.AuthWindow != 30*time.Second || cfg.AuthLockout != time.Hour || cfg.MaxConns != 512 || cfg.MaxWatches != 64 {
		t.Fatalf("got %+v", cfg)
	}

	for _, bad := range []string{
		"cors_origins: [app.example.com]",
		"cors_origins: [\"https://app.example.com/path\"]",
		"cors_origins: [\"ftp://app.example.com\"]",
		"cors_origins: [\"*\"]",
		"allowed_hosts: [\"ndb.internal:7070\"]",
		"allowed_hosts: [\"http://ndb.internal\"]",
		"allowed_hosts: [\"\"]",
		"auth_failures: -1",
		"auth_window: soon",
		"auth_lockout: 0s",
		"max_conns: -1",
		"max_watches: -1",
	} {
		if _, err := config.Load(write(t, bad)); !errors.Is(err, config.ErrInvalid) {
			t.Fatalf("%q: err = %v, want ErrInvalid", bad, err)
		}
	}
}
