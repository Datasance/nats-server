package config

import (
	"os"
	"path/filepath"
	"reflect"
	"testing"
	"time"
)

func clearEnv(t *testing.T, keys ...string) {
	t.Helper()
	for _, k := range keys {
		t.Setenv(k, "")
	}
}

func TestGetNatsConf_default(t *testing.T) {
	clearEnv(t, EnvNatsConf)
	if got := GetNatsConf(); got != DefaultNatsConf {
		t.Fatalf("GetNatsConf() = %q, want %q", got, DefaultNatsConf)
	}
}

func TestGetNatsConf_override(t *testing.T) {
	t.Setenv(EnvNatsConf, "/custom/server.conf")
	if got := GetNatsConf(); got != "/custom/server.conf" {
		t.Fatalf("GetNatsConf() = %q, want /custom/server.conf", got)
	}
}

func TestGetNatsTLSDir(t *testing.T) {
	tests := []struct {
		name   string
		tlsDir string
		sslDir string
		want   string
	}{
		{
			name: "default when unset",
			want: DefaultNatsTLSDir,
		},
		{
			name:   "NATS_TLS_DIR takes precedence",
			tlsDir: "/tls/primary",
			sslDir: "/ssl/fallback",
			want:   "/tls/primary",
		},
		{
			name:   "NATS_SSL_DIR deprecated fallback",
			sslDir: "/ssl/legacy",
			want:   "/ssl/legacy",
		},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			clearEnv(t, EnvNatsTLSDir, EnvNatsSSLDir)
			if tt.tlsDir != "" {
				t.Setenv(EnvNatsTLSDir, tt.tlsDir)
			}
			if tt.sslDir != "" {
				t.Setenv(EnvNatsSSLDir, tt.sslDir)
			}
			if got := GetNatsTLSDir(); got != tt.want {
				t.Fatalf("GetNatsTLSDir() = %q, want %q", got, tt.want)
			}
		})
	}
}

func TestGetNatsServerMode(t *testing.T) {
	tests := []struct {
		name string
		env  string
		want string
	}{
		{name: "default", want: DefaultNatsServerMode},
		{name: "trim and lower", env: "  LEAF  ", want: "leaf"},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			clearEnv(t, EnvNatsServerMode)
			if tt.env != "" {
				t.Setenv(EnvNatsServerMode, tt.env)
			}
			if got := GetNatsServerMode(); got != tt.want {
				t.Fatalf("GetNatsServerMode() = %q, want %q", got, tt.want)
			}
		})
	}
}

func TestGetNatsMonitorPort(t *testing.T) {
	tests := []struct {
		name string
		env  string
		want int
	}{
		{name: "default", want: DefaultNatsMonitorPort},
		{name: "valid override", env: "9090", want: 9090},
		{name: "zero disables", env: "0", want: 0},
		{name: "invalid falls back", env: "not-a-port", want: DefaultNatsMonitorPort},
		{name: "out of range falls back", env: "70000", want: DefaultNatsMonitorPort},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			clearEnv(t, EnvNatsMonitorPort)
			if tt.env != "" {
				t.Setenv(EnvNatsMonitorPort, tt.env)
			}
			if got := GetNatsMonitorPort(); got != tt.want {
				t.Fatalf("GetNatsMonitorPort() = %d, want %d", got, tt.want)
			}
		})
	}
}

func TestGetNatsSysUserCredPath(t *testing.T) {
	clearEnv(t, EnvNatsSysUserCredPath, EnvNatsCredsDir)
	if got := GetNatsSysUserCredPath(); got != "" {
		t.Fatalf("GetNatsSysUserCredPath() = %q, want empty", got)
	}

	t.Setenv(EnvNatsCredsDir, "/etc/nats/creds/")
	t.Setenv(EnvNatsSysUserCredPath, "sys.creds")
	if got := GetNatsSysUserCredPath(); got != filepath.Join("/etc/nats/creds/", "sys.creds") {
		t.Fatalf("GetNatsSysUserCredPath() = %q, want joined relative path", got)
	}

	t.Setenv(EnvNatsSysUserCredPath, "/abs/sys.creds")
	if got := GetNatsSysUserCredPath(); got != "/abs/sys.creds" {
		t.Fatalf("GetNatsSysUserCredPath() = %q, want absolute path", got)
	}
}

func TestGetJetStreamStoreDir(t *testing.T) {
	dir := t.TempDir()
	confPath := filepath.Join(dir, "server.conf")

	writeConf := func(content string) {
		t.Helper()
		if err := os.WriteFile(confPath, []byte(content), 0o644); err != nil {
			t.Fatalf("write config: %v", err)
		}
	}

	t.Run("from env absolute", func(t *testing.T) {
		clearEnv(t, EnvNatsJetStreamStoreDir)
		t.Setenv(EnvNatsJetStreamStoreDir, "/data/jetstream")
		if got := GetJetStreamStoreDir(confPath); got != "/data/jetstream" {
			t.Fatalf("GetJetStreamStoreDir() = %q, want /data/jetstream", got)
		}
	})

	t.Run("from env relative to config dir", func(t *testing.T) {
		clearEnv(t, EnvNatsJetStreamStoreDir)
		t.Setenv(EnvNatsJetStreamStoreDir, "js-store")
		want := filepath.Join(dir, "js-store")
		if got := GetJetStreamStoreDir(confPath); got != want {
			t.Fatalf("GetJetStreamStoreDir() = %q, want %q", got, want)
		}
	})

	t.Run("from config absolute store_dir", func(t *testing.T) {
		clearEnv(t, EnvNatsJetStreamStoreDir)
		writeConf("jetstream {\n  store_dir: \"/var/lib/jetstream\"\n}\n")
		if got := GetJetStreamStoreDir(confPath); got != "/var/lib/jetstream" {
			t.Fatalf("GetJetStreamStoreDir() = %q, want /var/lib/jetstream", got)
		}
	})

	t.Run("from config relative store_dir", func(t *testing.T) {
		clearEnv(t, EnvNatsJetStreamStoreDir)
		writeConf("jetstream {\n  store_dir: \"data/js\"\n}\n")
		want := filepath.Join(dir, "data/js")
		if got := GetJetStreamStoreDir(confPath); got != want {
			t.Fatalf("GetJetStreamStoreDir() = %q, want %q", got, want)
		}
	})

	t.Run("missing config returns empty", func(t *testing.T) {
		clearEnv(t, EnvNatsJetStreamStoreDir)
		missing := filepath.Join(dir, "missing.conf")
		if got := GetJetStreamStoreDir(missing); got != "" {
			t.Fatalf("GetJetStreamStoreDir() = %q, want empty", got)
		}
	})
}

func TestWatchdogRestartLimitSettings(t *testing.T) {
	t.Setenv(EnvNatsWatchdogMaxRestarts, "")
	t.Setenv(EnvNatsWatchdogRestartWindow, "")
	if got := GetWatchdogMaxRestarts(); got != 3 {
		t.Errorf("default max restarts = %d, want 3", got)
	}
	if got := GetWatchdogRestartWindow(); got != 30*time.Minute {
		t.Errorf("default window = %v, want 30m", got)
	}
	t.Setenv(EnvNatsWatchdogMaxRestarts, "0")
	t.Setenv(EnvNatsWatchdogRestartWindow, "1h")
	if got := GetWatchdogMaxRestarts(); got != 0 {
		t.Errorf("max restarts = %d, want 0 (no limit)", got)
	}
	if got := GetWatchdogRestartWindow(); got != time.Hour {
		t.Errorf("window = %v, want 1h", got)
	}
	t.Setenv(EnvNatsWatchdogMaxRestarts, "-1")
	t.Setenv(EnvNatsWatchdogRestartWindow, "0")
	if got := GetWatchdogMaxRestarts(); got != 3 {
		t.Errorf("invalid max restarts = %d, want 3", got)
	}
	if got := GetWatchdogRestartWindow(); got != 30*time.Minute {
		t.Errorf("invalid window = %v, want 30m", got)
	}
}

func TestWatchdogSettings(t *testing.T) {
	tests := []struct {
		name                   string
		interval, timeout, max string
		wantInterval           time.Duration
		wantTimeout            time.Duration
		wantFailures           int
	}{
		{name: "defaults", wantInterval: 30 * time.Second, wantTimeout: 10 * time.Second, wantFailures: 3},
		{name: "set", interval: "1m", timeout: "5s", max: "5", wantInterval: time.Minute, wantTimeout: 5 * time.Second, wantFailures: 5},
		{name: "interval 0 turns it off", interval: "0", wantInterval: 0, wantTimeout: 10 * time.Second, wantFailures: 3},
		{name: "interval 0s turns it off", interval: "0s", wantInterval: 0, wantTimeout: 10 * time.Second, wantFailures: 3},
		{name: "invalid values fall back", interval: "soon", timeout: "0", max: "0", wantInterval: 30 * time.Second, wantTimeout: 10 * time.Second, wantFailures: 3},
		{name: "negative values fall back", interval: "-5s", timeout: "-1s", max: "-2", wantInterval: 30 * time.Second, wantTimeout: 10 * time.Second, wantFailures: 3},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			t.Setenv(EnvNatsWatchdogInterval, tt.interval)
			t.Setenv(EnvNatsWatchdogTimeout, tt.timeout)
			t.Setenv(EnvNatsWatchdogFailures, tt.max)
			if got := GetWatchdogInterval(); got != tt.wantInterval {
				t.Errorf("GetWatchdogInterval() = %v, want %v", got, tt.wantInterval)
			}
			if got := GetWatchdogTimeout(); got != tt.wantTimeout {
				t.Errorf("GetWatchdogTimeout() = %v, want %v", got, tt.wantTimeout)
			}
			if got := GetWatchdogFailures(); got != tt.wantFailures {
				t.Errorf("GetWatchdogFailures() = %d, want %d", got, tt.wantFailures)
			}
		})
	}
}

func TestShutdownSettings(t *testing.T) {
	t.Setenv(EnvNatsShutdownTimeout, "")
	t.Setenv(EnvNatsShutdownLameDuck, "")
	if got := GetShutdownTimeout(); got != 8*time.Second {
		t.Errorf("default timeout = %v, want 8s", got)
	}
	if GetShutdownLameDuck() {
		t.Error("lame duck on by default, want off")
	}
	t.Setenv(EnvNatsShutdownTimeout, "3m")
	t.Setenv(EnvNatsShutdownLameDuck, "true")
	if got := GetShutdownTimeout(); got != 3*time.Minute {
		t.Errorf("timeout = %v, want 3m", got)
	}
	if !GetShutdownLameDuck() {
		t.Error("lame duck off, want on")
	}
	t.Setenv(EnvNatsShutdownTimeout, "0")
	t.Setenv(EnvNatsShutdownLameDuck, "maybe")
	if got := GetShutdownTimeout(); got != 8*time.Second {
		t.Errorf("invalid timeout = %v, want 8s", got)
	}
	if GetShutdownLameDuck() {
		t.Error("invalid lame duck value turned it on, want off")
	}
}

func TestJetStreamPurgeSettings(t *testing.T) {
	t.Setenv(EnvNatsJetStreamPurge, "")
	t.Setenv(EnvNatsJetStreamPurgeGrace, "")
	if !GetJetStreamPurge() {
		t.Error("purge off by default, want on")
	}
	if got := GetJetStreamPurgeGrace(); got != time.Hour {
		t.Errorf("default grace = %v, want 1h", got)
	}
	t.Setenv(EnvNatsJetStreamPurge, "false")
	t.Setenv(EnvNatsJetStreamPurgeGrace, "0")
	if GetJetStreamPurge() {
		t.Error("purge on, want off")
	}
	if got := GetJetStreamPurgeGrace(); got != 0 {
		t.Errorf("grace = %v, want 0 (purge at once)", got)
	}
	t.Setenv(EnvNatsJetStreamPurge, "nope")
	t.Setenv(EnvNatsJetStreamPurgeGrace, "-1h")
	if !GetJetStreamPurge() {
		t.Error("invalid purge value turned it off, want on")
	}
	if got := GetJetStreamPurgeGrace(); got != time.Hour {
		t.Errorf("invalid grace = %v, want 1h", got)
	}
}

func TestParseJetStreamStoreDirForms(t *testing.T) {
	cases := []struct{ name, conf, want string }{
		{"block colon quoted", "jetstream {\n  store_dir: \"/a\"\n}\n", "/a"},
		{"one line", "jetstream { store_dir: /b, max_mem: 1G }\n", "/b"},
		{"equals", "jetstream = {\n store_dir = '/c'\n}\n", "/c"},
		{"space separator", "jetstream {\n store_dir /d\n}\n", "/d"},
		{"jetstream colon brace", "jetstream: { store_dir: \"/e\" }", "/e"},
		{"after other blocks", "leafnodes { remotes = [ { url: \"x\" } ] }\njetstream {\n  max_file_store: 1G\n  store_dir: /f\n}\n", "/f"},
		{"comments ignored", "# jetstream { store_dir: /wrong }\njetstream {\n  // store_dir: /wrong\n  store_dir: /g # trailing\n}\n", "/g"},
		{"nested block skipped", "jetstream {\n  limits { store_dir: /wrong }\n  store_dir: /h\n}\n", "/h"},
		{"key prefix not matched", "jetstream {\n  store_dir_x: /wrong\n}\n", ""},
		{"jetstream bool", "jetstream: enabled\n", ""},
		{"no jetstream", "port: 4222\n", ""},
	}
	for _, c := range cases {
		t.Run(c.name, func(t *testing.T) {
			p := filepath.Join(t.TempDir(), "server.conf")
			if err := os.WriteFile(p, []byte(c.conf), 0o600); err != nil {
				t.Fatal(err)
			}
			if got := parseJetStreamStoreDirFromConfig(p); got != c.want {
				t.Fatalf("store_dir = %q, want %q", got, c.want)
			}
		})
	}
}

func TestParseJetStreamStoreDirSkipsQuotedBraces(t *testing.T) {
	p := filepath.Join(t.TempDir(), "server.conf")
	conf := "jetstream {\n  domain: \"a{b\"\n  store_dir: /q\n}\n"
	if err := os.WriteFile(p, []byte(conf), 0o600); err != nil {
		t.Fatal(err)
	}
	if got := parseJetStreamStoreDirFromConfig(p); got != "/q" {
		t.Fatalf("store_dir = %q, want /q", got)
	}
}

func TestGetNatsClientURL(t *testing.T) {
	tests := []struct {
		name, url, ca, mqttCert, tlsDir string
		wantURL, wantCA                 string
		wantDefault                     bool
	}{
		{name: "nothing set", wantURL: "nats://127.0.0.1:4222", wantDefault: true},
		{name: "CA turns TLS on", ca: "/ca/ca.crt", wantURL: "tls://127.0.0.1:4222", wantCA: "/ca/ca.crt", wantDefault: true},
		{name: "relative CA", ca: "mqtt/ca.crt", tlsDir: "/certs", wantURL: "tls://127.0.0.1:4222", wantCA: "/certs/mqtt/ca.crt", wantDefault: true},
		{name: "CA of the MQTT certificate", mqttCert: "nats-mqtt-server-a", tlsDir: "/certs", wantURL: "tls://127.0.0.1:4222", wantCA: "/certs/nats-mqtt-server-a/ca.crt", wantDefault: true},
		{name: "explicit CA wins", ca: "/ca/ca.crt", mqttCert: "nats-mqtt-server-a", wantURL: "tls://127.0.0.1:4222", wantCA: "/ca/ca.crt", wantDefault: true},
		{name: "explicit URL wins", url: "nats://127.0.0.1:4333", ca: "/ca/ca.crt", wantURL: "nats://127.0.0.1:4333", wantCA: "/ca/ca.crt"},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			t.Setenv(EnvNatsClientURL, tt.url)
			t.Setenv(EnvNatsCAPath, tt.ca)
			t.Setenv(EnvNatsMQTTCertName, tt.mqttCert)
			t.Setenv(EnvNatsTLSDir, tt.tlsDir)
			url, isDefault := GetNatsClientURL()
			if url != tt.wantURL || isDefault != tt.wantDefault || GetNatsCAPath() != tt.wantCA {
				t.Fatalf("url=%q default=%t ca=%q, want %q %t %q", url, isDefault, GetNatsCAPath(), tt.wantURL, tt.wantDefault, tt.wantCA)
			}
		})
	}
}

func TestReadJetStreamStore(t *testing.T) {
	const unknown = "<unknown>"
	tests := []struct {
		name, conf, env     string
		wantDir, wantDomain string // wantDir "" means not found
	}{
		{name: "server template", conf: "port: 4222\njetstream: {\n  store_dir: /data\n  domain: \"iofog\"\n  key: \"a}b\"\n}\n", wantDir: "/data", wantDomain: "iofog"},
		{name: "one line, other case", conf: `jetstream { Store_Dir = "/data", Domain = edge-1 }`, wantDir: "/data", wantDomain: "edge-1"},
		{name: "short store key", conf: `jetstream { max_file_store: 1G, store: /data }`, wantDir: "/data"},
		{name: "no domain", conf: `jetstream { store_dir: /data }`, wantDir: "/data"},
		{name: "relative dir", conf: `jetstream { store_dir: "js" }`, wantDir: "/work/js"},
		{name: "variables", conf: `jetstream { store_dir: $TEST_JS_DIR, domain: $TEST_JS_DOMAIN }`, wantDir: "/from-env", wantDomain: "env-domain"},
		{name: "quoted variable is text", conf: `jetstream { store_dir: /data, domain: "$TEST_JS_DOMAIN" }`, wantDir: "/data", wantDomain: "$TEST_JS_DOMAIN"},
		{name: "unset variable", conf: `jetstream { store_dir: /data, domain: $TEST_JS_UNSET }`, wantDir: "/data", wantDomain: unknown},
		{name: "include in the block", conf: "jetstream {\n store_dir: /data\n include ./js.conf\n}", wantDir: "/data", wantDomain: unknown},
		{name: "commented domain", conf: "jetstream {\n store_dir: /data\n # domain: old\n}", wantDir: "/data"},
		{name: "config wins over the environment", conf: `jetstream { store_dir: /data }`, env: "/other", wantDir: "/data"},
		{name: "directory from the environment", conf: `jetstream { max_mem: 1G }`, env: "/other", wantDir: "/other"},
		{name: "account block only", conf: `accounts { A { jetstream { store_dir: /data } } }`, env: "/other"},
		{name: "account block before the server block", conf: "accounts { A { jetstream: { max_mem: 1 } } }\njetstream { store_dir: /data, domain: d }", wantDir: "/data", wantDomain: "d"},
		{name: "off", conf: "port: 4222", env: "/other"},
	}
	t.Setenv("TEST_JS_DIR", "/from-env")
	t.Setenv("TEST_JS_DOMAIN", "env-domain")
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			t.Setenv(EnvNatsJetStreamStoreDir, tt.env)
			conf := filepath.Join(t.TempDir(), "server.conf")
			if err := os.WriteFile(conf, []byte(tt.conf), 0o600); err != nil {
				t.Fatal(err)
			}
			st, ok := ReadJetStreamStore(conf, "/work")
			if ok != (tt.wantDir != "") {
				t.Fatalf("ok = %t, store %+v", ok, st)
			}
			if !ok {
				return
			}
			domain := unknown
			if st.Domain != nil {
				domain = *st.Domain
			}
			if st.Dir != tt.wantDir || domain != tt.wantDomain {
				t.Fatalf("dir=%q domain=%q, want %q %q", st.Dir, domain, tt.wantDir, tt.wantDomain)
			}
		})
	}
}

func TestReadJetStreamStore_keys(t *testing.T) {
	t.Setenv("TEST_JS_KEY", "new")
	for block, want := range map[string][]string{
		`key: $TEST_JS_KEY, prev_key: "old"`: {"new", "old"},
		`ek: a, prev_ek: $TEST_JS_UNSET`:     {"a"},
		`cipher: aes`:                        nil,
	} {
		conf := filepath.Join(t.TempDir(), "server.conf")
		if err := os.WriteFile(conf, []byte("jetstream { store_dir: /data, "+block+" }"), 0o600); err != nil {
			t.Fatal(err)
		}
		if st, _ := ReadJetStreamStore(conf, "/work"); !reflect.DeepEqual(st.Keys, want) {
			t.Errorf("%s: keys = %q, want %q", block, st.Keys, want)
		}
	}
}

func TestReadJetStreamStore_encrypted(t *testing.T) {
	t.Setenv("TEST_JS_KEY", "lab-only")
	t.Setenv("TEST_JS_EMPTY", "")
	for block, want := range map[string]bool{
		`key: "lab-only"`:           true,
		`EK = lab-only`:             true,
		`encryption_key: "k", x: 1`: true,
		`key: $TEST_JS_KEY`:         true,
		`key: $TEST_JS_UNSET`:       true, // set, but with a value the wrapper can't read
		`key: $TEST_JS_EMPTY`:       false,
		`key: ""`:                   false,
		`prev_key: "old"`:           false,
		`# key: "lab-only"`:         false,
		`domain: key`:               false,
		`max_mem: 1G, key: k`:       true,
		`tag: /data/key`:            false,
		`cipher: aes`:               false,
	} {
		conf := filepath.Join(t.TempDir(), "server.conf")
		if err := os.WriteFile(conf, []byte("jetstream {\n store_dir: /data\n "+block+"\n}"), 0o600); err != nil {
			t.Fatal(err)
		}
		if st, ok := ReadJetStreamStore(conf, "/work"); !ok || st.Encrypted != want {
			t.Errorf("%s: encrypted = %t (ok %t), want %t", block, st.Encrypted, ok, want)
		}
	}
}
