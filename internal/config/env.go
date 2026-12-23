package config

import (
	"log"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"sync"
	"time"
)

const (
	EnvNatsConf                  = "NATS_CONF"
	EnvNatsAccounts              = "NATS_ACCOUNTS"
	EnvNatsTLSDir                = "NATS_TLS_DIR"
	EnvNatsSSLDir                = "NATS_SSL_DIR"
	EnvNatsJWTDir                = "NATS_JWT_DIR"
	EnvNatsJWTMountDir           = "NATS_JWT_MOUNT_DIR"
	EnvNatsServerMode            = "NATS_SERVER_MODE"
	EnvNatsCredsDir              = "NATS_CREDS_DIR" // #nosec G101 -- env var name, not a credential
	EnvNatsServerBin             = "NATS_SERVER_BIN"
	EnvNatsMonitorPort           = "NATS_MONITOR_PORT"
	EnvNatsSysUserCredPath       = "NATS_SYS_USER_CRED_PATH" // #nosec G101 -- env var name, not a credential
	EnvNatsClientURL             = "NATS_CLIENT_URL"
	EnvNatsCAPath                = "NATS_CA_PATH"
	EnvNatsMQTTCertName          = "NATS_MQTT_CERT_NAME"
	EnvNatsJetStreamStoreDir     = "NATS_JETSTREAM_STORE_DIR"
	EnvNatsWatchdogInterval      = "NATS_WATCHDOG_INTERVAL"
	EnvNatsWatchdogTimeout       = "NATS_WATCHDOG_TIMEOUT"
	EnvNatsWatchdogFailures      = "NATS_WATCHDOG_FAILURES"
	EnvNatsWatchdogMaxRestarts   = "NATS_WATCHDOG_MAX_RESTARTS"
	EnvNatsWatchdogRestartWindow = "NATS_WATCHDOG_RESTART_WINDOW"
	EnvNatsShutdownTimeout       = "NATS_SHUTDOWN_TIMEOUT"
	EnvNatsShutdownLameDuck      = "NATS_SHUTDOWN_LAME_DUCK"
	EnvNatsJetStreamPurge        = "NATS_JETSTREAM_PURGE"
	EnvNatsJetStreamPurgeGrace   = "NATS_JETSTREAM_PURGE_GRACE"
	DefaultNatsConf              = "/etc/nats/config/server.conf"
	DefaultNatsAccounts          = "/etc/nats/config/accounts.conf"
	DefaultNatsTLSDir            = "/etc/nats/certs"
	DefaultNatsJWTDir            = "/home/runner/nats/jwt"
	DefaultNatsJWTMountDir       = "/tmp/nats/jwt"
	DefaultNatsServerMode        = "server"
	DefaultNatsCredsDir          = "/etc/nats/creds/" // #nosec G101 -- default mount path, not a credential
	DefaultNatsServerBin         = "/home/runner/bin/nats-server"
	DefaultNatsMonitorPort       = 8222
	DefaultNatsClientURL         = "nats://127.0.0.1:4222"
	DefaultNatsClientTLSURL      = "tls://127.0.0.1:4222"
	DefaultWatchdogInterval      = 30 * time.Second
	DefaultWatchdogTimeout       = 10 * time.Second
	DefaultWatchdogFailures      = 3
	DefaultWatchdogMaxRestarts   = 3
	DefaultWatchdogRestartWindow = 30 * time.Minute
	DefaultShutdownTimeout       = 8 * time.Second
	DefaultJetStreamPurgeGrace   = time.Hour
)

// GetNatsConf returns the server config file path from NATS_CONF, or DefaultNatsConf if unset.
func GetNatsConf() string {
	if p := os.Getenv(EnvNatsConf); p != "" {
		return p
	}
	return DefaultNatsConf
}

// GetNatsAccounts returns the account config file path from NATS_ACCOUNTS, or DefaultNatsAccounts if unset.
func GetNatsAccounts() string {
	if p := os.Getenv(EnvNatsAccounts); p != "" {
		return p
	}
	return DefaultNatsAccounts
}

var natsSSLDirDeprecation sync.Once

// GetNatsTLSDir returns the TLS certs directory from NATS_TLS_DIR, or DefaultNatsTLSDir if unset.
// If NATS_TLS_DIR is unset, NATS_SSL_DIR is accepted as a deprecated fallback.
func GetNatsTLSDir() string {
	if p := os.Getenv(EnvNatsTLSDir); p != "" {
		return p
	}
	if p := os.Getenv(EnvNatsSSLDir); p != "" {
		natsSSLDirDeprecation.Do(func() {
			log.Printf("%s is deprecated; use %s instead", EnvNatsSSLDir, EnvNatsTLSDir)
		})
		return p
	}
	return DefaultNatsTLSDir
}

// GetNatsJWTDir returns the JWT directory from NATS_JWT_DIR, or DefaultNatsJWTDir if unset.
func GetNatsJWTDir() string {
	if p := os.Getenv(EnvNatsJWTDir); p != "" {
		return p
	}
	return DefaultNatsJWTDir
}

// GetNatsJWTMountDir returns the JWT mount directory from NATS_JWT_MOUNT_DIR, or DefaultNatsJWTMountDir if unset.
func GetNatsJWTMountDir() string {
	if p := os.Getenv(EnvNatsJWTMountDir); p != "" {
		return p
	}
	return DefaultNatsJWTMountDir
}

// GetNatsServerMode returns the server mode from NATS_SERVER_MODE, or DefaultNatsServerMode if unset.
// Returned value is trimmed and lowercased for comparison (e.g. "server", "leaf").
func GetNatsServerMode() string {
	s := strings.TrimSpace(os.Getenv(EnvNatsServerMode))
	if s == "" {
		return DefaultNatsServerMode
	}
	return strings.ToLower(s)
}

// GetNatsCredsDir returns the creds directory from NATS_CREDS_DIR, or DefaultNatsCredsDir if unset.
func GetNatsCredsDir() string {
	if p := os.Getenv(EnvNatsCredsDir); p != "" {
		return p
	}
	return DefaultNatsCredsDir
}

// GetNatsServerBin returns the nats-server binary path from NATS_SERVER_BIN, or DefaultNatsServerBin if unset.
func GetNatsServerBin() string {
	if p := os.Getenv(EnvNatsServerBin); p != "" {
		return p
	}
	return DefaultNatsServerBin
}

// GetNatsMonitorPort returns the HTTP monitoring port from NATS_MONITOR_PORT, or DefaultNatsMonitorPort (8222) if unset or invalid.
// Set to 0 to disable monitoring.
func GetNatsMonitorPort() int {
	s := os.Getenv(EnvNatsMonitorPort)
	if s == "" {
		return DefaultNatsMonitorPort
	}
	port, err := strconv.Atoi(s)
	if err != nil || port < 0 || port > 65535 {
		return DefaultNatsMonitorPort
	}
	return port
}

// GetNatsSysUserCredPath returns the system user credentials file path from NATS_SYS_USER_CRED_PATH.
// If the value is not an absolute path, it is resolved relative to NATS_CREDS_DIR.
// Returns empty string if unset.
func GetNatsSysUserCredPath() string {
	p := os.Getenv(EnvNatsSysUserCredPath)
	if p == "" {
		return ""
	}
	if filepath.IsAbs(p) {
		return p
	}
	return filepath.Join(GetNatsCredsDir(), p)
}

// GetNatsCAPath returns the file with the CA certificates for the wrapper's own client
// connections from NATS_CA_PATH. A relative path is resolved against NATS_TLS_DIR.
// If unset, it is ca.crt in the MQTT certificate folder, NATS_TLS_DIR/NATS_MQTT_CERT_NAME,
// because the client port uses the MQTT certificate. Returns empty string if both are unset.
func GetNatsCAPath() string {
	p := os.Getenv(EnvNatsCAPath)
	if p == "" {
		name := os.Getenv(EnvNatsMQTTCertName)
		if name == "" {
			return ""
		}
		p = filepath.Join(name, "ca.crt")
	}
	if filepath.IsAbs(p) {
		return p
	}
	return filepath.Join(GetNatsTLSDir(), p)
}

// GetNatsClientURL returns the NATS client URL from NATS_CLIENT_URL. If unset, it returns
// the default for the local server, DefaultNatsClientTLSURL when a CA is known (GetNatsCAPath) and
// DefaultNatsClientURL otherwise, and true.
func GetNatsClientURL() (url string, isDefault bool) {
	if u := os.Getenv(EnvNatsClientURL); u != "" {
		return u, false
	}
	if GetNatsCAPath() != "" {
		return DefaultNatsClientTLSURL, true
	}
	return DefaultNatsClientURL, true
}

// GetJetStreamStoreDir returns the JetStream store directory. If NATS_JETSTREAM_STORE_DIR is set, uses it
// (resolving relative paths against the server config file's directory). Otherwise parses jetstream.store_dir
// from the server config file. Returns empty string if unset or parse fails.
func GetJetStreamStoreDir(serverConfPath string) string {
	if p := os.Getenv(EnvNatsJetStreamStoreDir); p != "" {
		if filepath.IsAbs(p) {
			return p
		}
		return filepath.Join(filepath.Dir(serverConfPath), p)
	}
	storeDir := parseJetStreamStoreDirFromConfig(serverConfPath)
	if storeDir == "" {
		return ""
	}
	if filepath.IsAbs(storeDir) {
		return storeDir
	}
	return filepath.Join(filepath.Dir(serverConfPath), storeDir)
}

// parseJetStreamStoreDirFromConfig reads the server config file and extracts the
// jetstream store_dir value. It handles block and one-line forms, ":" "=" or space
// separators, quoted values and comments. It does not follow include files or expand
// variables; the wrapper prefers the running server's /varz. Returns "" when not found.
func parseJetStreamStoreDirFromConfig(path string) string {
	data, err := os.ReadFile(path) // #nosec G304 -- server config path from NATS_CONF contract
	if err != nil {
		return ""
	}
	src := stripConfComments(string(data))
	for i := 0; i < len(src); {
		j := strings.Index(src[i:], "jetstream")
		if j < 0 {
			return ""
		}
		start := i + j
		i = start + len("jetstream")
		if start > 0 && isConfKeyChar(src[start-1]) {
			continue
		}
		rest := strings.TrimLeft(src[i:], " \t\r\n:=")
		if !strings.HasPrefix(rest, "{") {
			continue
		}
		body := braceBody(rest)
		if v := storeDirInBlock(body); v != "" {
			return v
		}
	}
	return ""
}

// stripConfComments removes # and // comments outside quoted strings.
func stripConfComments(s string) string {
	b := make([]byte, 0, len(s))
	var quote byte
	for i := 0; i < len(s); i++ {
		c := s[i]
		if quote != 0 {
			if c == quote {
				quote = 0
			}
			b = append(b, c)
			continue
		}
		if c == '"' || c == '\'' {
			quote = c
			b = append(b, c)
			continue
		}
		if c == '#' || (c == '/' && i+1 < len(s) && s[i+1] == '/') {
			for i < len(s) && s[i] != '\n' {
				i++
			}
			b = append(b, '\n')
			continue
		}
		b = append(b, c)
	}
	return string(b)
}

// braceBody returns the text inside the braces that s starts with.
func braceBody(s string) string {
	depth := 0
	var quote byte
	for i := 0; i < len(s); i++ {
		c := s[i]
		switch {
		case quote != 0:
			if c == quote {
				quote = 0
			}
		case c == '"' || c == '\'':
			quote = c
		case c == '{':
			depth++
		case c == '}':
			depth--
			if depth == 0 {
				return s[1:i]
			}
		}
	}
	return s[1:]
}

// storeDirInBlock finds store_dir at the top level of a jetstream block body.
func storeDirInBlock(body string) string {
	v, _, _ := valueInBlock(body, "store_dir")
	return v
}

// valueInBlock finds key (in any case, as nats-server reads it) at the top level of a
// block body, and reports whether its value is quoted.
func valueInBlock(body, key string) (value string, quoted, found bool) {
	depth := 0
	for i := 0; i < len(body); i++ {
		switch body[i] {
		case '"', '\'':
			// Skip a quoted value.
			if end := strings.IndexByte(body[i+1:], body[i]); end >= 0 {
				i += end + 1
			}
			continue
		case '{':
			depth++
			continue
		case '}':
			depth--
			continue
		}
		if depth != 0 || len(body)-i < len(key) || !strings.EqualFold(body[i:i+len(key)], key) {
			continue
		}
		// A key starts a line or follows a separator; the same word elsewhere is a value.
		if before := strings.TrimRight(body[:i], " \t\r"); before != "" && !strings.ContainsRune("\n,;}", rune(before[len(before)-1])) {
			continue
		}
		rest := body[i+len(key):]
		if rest == "" || isConfKeyChar(rest[0]) {
			continue
		}
		rest = strings.TrimLeft(rest, " \t:=")
		if rest == "" {
			return "", false, true
		}
		if q := rest[0]; q == '"' || q == '\'' {
			if end := strings.IndexByte(rest[1:], q); end >= 0 {
				return rest[1 : 1+end], true, true
			}
			return "", true, true
		}
		end := strings.IndexAny(rest, " \t\r\n,;}")
		if end < 0 {
			end = len(rest)
		}
		return rest[:end], false, true
	}
	return "", false, false
}

// JetStreamStore is the JetStream store a server config describes.
type JetStreamStore struct {
	Dir string // store_dir, absolute
	// Domain is the JetStream domain, "" for none. nil means it could not be read.
	Domain *string
	// Encrypted reports that the block sets an encryption key for the store.
	Encrypted bool
	// Keys are the current and the previous encryption key, as far as they can be read.
	Keys []string
}

// ReadJetStreamStore reads the store directory and the domain from the jetstream block of
// the server config, before nats-server runs. A relative store_dir is resolved against
// workDir, the working directory of nats-server. An unquoted $VARIABLE is read from the
// environment. NATS_JETSTREAM_STORE_DIR is used when the block has no readable store_dir.
// It reports false when the config has no top-level jetstream block (JetStream is off, or
// the block is in an include file, which is not followed) or no directory is known.
func ReadJetStreamStore(confPath, workDir string) (JetStreamStore, bool) {
	var st JetStreamStore
	data, err := os.ReadFile(confPath) // #nosec G304 -- server config path from NATS_CONF contract
	if err != nil {
		return st, false
	}
	body, ok := topLevelBlock(stripConfComments(string(data)), "jetstream")
	if !ok {
		return st, false
	}
	for _, key := range []string{"store_dir", "storedir", "store"} { // the names nats-server accepts
		if v, ok := blockValue(body, key); ok && v != "" {
			st.Dir = v
			break
		}
	}
	if st.Dir == "" {
		st.Dir = os.Getenv(EnvNatsJetStreamStoreDir)
	}
	if st.Dir == "" {
		return st, false
	}
	if !filepath.IsAbs(st.Dir) {
		st.Dir = filepath.Join(workDir, st.Dir)
	}
	if v, ok := blockValue(body, "domain"); ok {
		st.Domain = &v
	}
	for _, key := range []string{"key", "ek", "encryption_key"} { // the names nats-server accepts
		if _, _, found := valueInBlock(body, key); found {
			v, known := blockValue(body, key)
			st.Encrypted = v != "" || !known
			break
		}
	}
	for _, key := range []string{"key", "ek", "encryption_key", "prev_key", "prev_ek", "prev_encryption_key"} {
		if v, ok := blockValue(body, key); ok && v != "" {
			st.Keys = append(st.Keys, v)
		}
	}
	return st, true
}

// blockValue returns the value of key in a block body, "" when the key isn't there. It
// reports false when the value can't be known: a variable that isn't in the environment,
// no value on the same line, or a missing key in a block that includes another file.
func blockValue(body, key string) (string, bool) {
	v, quoted, found := valueInBlock(body, key)
	if !found {
		_, _, include := valueInBlock(body, "include")
		return "", !include
	}
	if name, isVar := strings.CutPrefix(v, "$"); isVar && !quoted {
		return os.LookupEnv(name)
	}
	return v, v != "" || quoted
}

// topLevelBlock returns the body of the block named key at the top level of a config
// without comments.
func topLevelBlock(src, key string) (string, bool) {
	depth := 0
	for i := 0; i < len(src); i++ {
		switch src[i] {
		case '"', '\'':
			if end := strings.IndexByte(src[i+1:], src[i]); end >= 0 {
				i += end + 1
			}
			continue
		case '{':
			depth++
			continue
		case '}':
			depth--
			continue
		}
		if depth != 0 || len(src)-i < len(key) || !strings.EqualFold(src[i:i+len(key)], key) {
			continue
		}
		if i > 0 && isConfKeyChar(src[i-1]) {
			continue
		}
		rest := strings.TrimLeft(src[i+len(key):], " \t\r\n:=")
		if strings.HasPrefix(rest, "{") {
			return braceBody(rest), true
		}
	}
	return "", false
}

func isConfKeyChar(c byte) bool {
	return c == '_' || c == '-' || c == '.' || (c >= 'a' && c <= 'z') || (c >= 'A' && c <= 'Z') || (c >= '0' && c <= '9')
}

// GetWatchdogInterval returns the time between watchdog probes from NATS_WATCHDOG_INTERVAL
// (a Go duration such as "30s"), or DefaultWatchdogInterval if unset or invalid.
// "0" or "0s" turns the watchdog off and returns 0.
func GetWatchdogInterval() time.Duration {
	return durationEnv(EnvNatsWatchdogInterval, DefaultWatchdogInterval, true)
}

// GetWatchdogTimeout returns the limit for one watchdog probe from NATS_WATCHDOG_TIMEOUT,
// or DefaultWatchdogTimeout if unset, invalid or not positive.
func GetWatchdogTimeout() time.Duration {
	return durationEnv(EnvNatsWatchdogTimeout, DefaultWatchdogTimeout, false)
}

// GetWatchdogFailures returns how many failed probes in a row count as a stall from
// NATS_WATCHDOG_FAILURES, or DefaultWatchdogFailures if unset, invalid or below 1.
func GetWatchdogFailures() int {
	s := strings.TrimSpace(os.Getenv(EnvNatsWatchdogFailures))
	if s == "" {
		return DefaultWatchdogFailures
	}
	n, err := strconv.Atoi(s)
	if err != nil || n < 1 {
		log.Printf("Invalid %s=%q, using %d", EnvNatsWatchdogFailures, s, DefaultWatchdogFailures) // #nosec G706 -- %q quotes and escapes the env value
		return DefaultWatchdogFailures
	}
	return n
}

// GetWatchdogMaxRestarts returns how many watchdog restarts are allowed within the restart
// window from NATS_WATCHDOG_MAX_RESTARTS, or DefaultWatchdogMaxRestarts if unset or invalid.
// 0 means no limit.
func GetWatchdogMaxRestarts() int {
	s := strings.TrimSpace(os.Getenv(EnvNatsWatchdogMaxRestarts))
	if s == "" {
		return DefaultWatchdogMaxRestarts
	}
	n, err := strconv.Atoi(s)
	if err != nil || n < 0 {
		log.Printf("Invalid %s=%q, using %d", EnvNatsWatchdogMaxRestarts, s, DefaultWatchdogMaxRestarts) // #nosec G706 -- %q quotes and escapes the env value
		return DefaultWatchdogMaxRestarts
	}
	return n
}

// GetWatchdogRestartWindow returns the window for NATS_WATCHDOG_MAX_RESTARTS from
// NATS_WATCHDOG_RESTART_WINDOW, or DefaultWatchdogRestartWindow if unset, invalid or not positive.
func GetWatchdogRestartWindow() time.Duration {
	return durationEnv(EnvNatsWatchdogRestartWindow, DefaultWatchdogRestartWindow, false)
}

// GetShutdownTimeout returns how long the wrapper waits for nats-server to exit after it
// forwards SIGTERM or SIGINT, from NATS_SHUTDOWN_TIMEOUT, or DefaultShutdownTimeout if unset,
// invalid or not positive. After that it sends SIGKILL.
func GetShutdownTimeout() time.Duration {
	return durationEnv(EnvNatsShutdownTimeout, DefaultShutdownTimeout, false)
}

// GetShutdownLameDuck reports whether the wrapper stops nats-server with lame duck mode
// (SIGUSR2) instead of SIGTERM, from NATS_SHUTDOWN_LAME_DUCK. Default false.
func GetShutdownLameDuck() bool {
	return boolEnv(EnvNatsShutdownLameDuck, false)
}

// GetJetStreamPurge reports whether the wrapper purges the JetStream data of accounts that
// are no longer in the resolver, from NATS_JETSTREAM_PURGE. Default true.
func GetJetStreamPurge() bool {
	return boolEnv(EnvNatsJetStreamPurge, true)
}

// GetJetStreamPurgeGrace returns how long an account must stay missing from the resolver
// before its JetStream data is purged, from NATS_JETSTREAM_PURGE_GRACE, or
// DefaultJetStreamPurgeGrace if unset or invalid. "0" or "0s" purges at once.
func GetJetStreamPurgeGrace() time.Duration {
	return durationEnv(EnvNatsJetStreamPurgeGrace, DefaultJetStreamPurgeGrace, true)
}

func boolEnv(key string, def bool) bool {
	s := strings.TrimSpace(os.Getenv(key))
	if s == "" {
		return def
	}
	b, err := strconv.ParseBool(s)
	if err != nil {
		log.Printf("Invalid %s=%q, using %t", key, s, def) // #nosec G706 -- %q quotes and escapes the env value
		return def
	}
	return b
}

func durationEnv(key string, def time.Duration, allowZero bool) time.Duration {
	s := strings.TrimSpace(os.Getenv(key))
	if s == "" {
		return def
	}
	if s == "0" && allowZero {
		return 0
	}
	d, err := time.ParseDuration(s)
	if err != nil || d < 0 || (d == 0 && !allowZero) {
		log.Printf("Invalid %s=%q, using %s", key, s, def) // #nosec G706 -- %q quotes and escapes the env value
		return def
	}
	return d
}
