// Package claimsync keeps the nats-server account resolver in step with the JWT mount,
// the way `nsc push` does: account JWTs go to $SYS.REQ.CLAIMS.UPDATE and operator-signed
// delete claims go to $SYS.REQ.CLAIMS.DELETE, and every answer is checked. Once
// nats-server runs, the resolver directory is never written to; NATS does that itself,
// with its own checks (older JWTs refused, deleted accounts kept out by a tombstone).
//
// Before nats-server starts, Prepare mirrors the mount into the resolver directory
// with the same rules.
package claimsync

import (
	"context"
	"crypto/sha256"
	"encoding/base64"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"log"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"sync"
	"time"
)

const (
	// JWTSuffix is the file suffix of an account JWT, named <account public key>.jwt.
	JWTSuffix = ".jwt"
	// DeleteClaimSuffix is the file suffix of an operator-signed delete claim for one
	// account, named <account public key>.delete-claim.
	DeleteClaimSuffix = ".delete-claim"
	// tombstoneSuffix is what nats-server adds to the JWT file of a deleted account
	// when the resolver keeps deleted accounts (allow_delete without hard_delete).
	tombstoneSuffix = ".deleted"
)

// Reply is the part of a nats-server claims answer the syncer uses.
type Reply struct {
	Data  *ReplyData  `json:"data,omitempty"`
	Error *ReplyError `json:"error,omitempty"`
}

// ReplyData is an accepted claim.
type ReplyData struct {
	Code    int    `json:"code"`
	Message string `json:"message"`
}

// ReplyError is a refused claim.
type ReplyError struct {
	Code        int    `json:"code"`
	Description string `json:"description"`
}

// Client sends claims to the running nats-server. An error means no answer arrived;
// an answer that refuses the claim is a Reply with Error set.
type Client interface {
	Update(ctx context.Context, accountJWT []byte) (*Reply, error)
	Delete(ctx context.Context, deleteClaim []byte) (*Reply, error)
}

// Result reports what a Sync could not do natively.
type Result struct {
	// Removed lists accounts whose JWT left the mount with no delete claim for them.
	// nats-server keeps such an account loaded; the control plane sends a delete claim
	// when an account is deleted, so this is an account that is no longer used here.
	Removed []string
	// NotApplied lists accounts whose delete claim nats-server could not apply: the
	// resolver has allow_delete false, or there are no system credentials to send it.
	NotApplied []string
}

// Syncer syncs one JWT mount into one nats-server. Prepare and Sync never overlap.
type Syncer struct {
	MountDir string // read-only mount written by the control plane
	JWTDir   string // nats-server resolver directory
	// Client sends claims; nil means no system credentials, so nothing can be sent.
	Client Client
	// Now returns the current time; nil means time.Now.
	Now func() time.Time

	mu      sync.Mutex
	applied map[string][32]byte // file name -> content hash nats-server has accepted or refused
	mount   map[string]int64    // account -> iat of its JWT in the mount at the last Prepare or Sync
	lastErr map[string]string   // file name -> last logged transport error
	// fallback holds the delete claims already reported in Result.NotApplied. It
	// outlives Prepare, so a claim the server keeps refusing causes one restart only.
	fallback map[string][32]byte
}

type mountFiles struct {
	jwts   map[string][]byte // account -> JWT
	claims map[string][]byte // account in the file name -> delete claim
	// covers maps each account to the newest delete claim that lists it and is valid
	// now; nats-server applies a claim to every account it lists.
	covers map[string][]byte
}

func (m mountFiles) empty() bool { return len(m.jwts) == 0 && len(m.claims) == 0 }

// readMount lists the mount. A missing mount reads as empty.
func readMount(dir string, now time.Time) (mountFiles, error) {
	m := mountFiles{jwts: map[string][]byte{}, claims: map[string][]byte{}, covers: map[string][]byte{}}
	entries, err := os.ReadDir(dir)
	if err != nil {
		if os.IsNotExist(err) {
			return m, nil
		}
		return m, err
	}
	for _, e := range entries {
		name := e.Name()
		if strings.HasPrefix(name, ".") {
			continue
		}
		var account string
		isClaim := false
		switch {
		case strings.HasSuffix(name, JWTSuffix):
			account = strings.TrimSuffix(name, JWTSuffix)
		case strings.HasSuffix(name, DeleteClaimSuffix):
			account, isClaim = strings.TrimSuffix(name, DeleteClaimSuffix), true
		default:
			continue
		}
		if account == "" {
			continue
		}
		// Stat follows the links of a ConfigMap volume.
		if info, err := os.Stat(filepath.Join(dir, name)); err != nil || info.IsDir() {
			continue
		}
		data, err := os.ReadFile(filepath.Join(dir, name)) // #nosec G304 -- file listed in the JWT mount
		if err != nil {
			return m, err
		}
		raw := []byte(strings.TrimSpace(string(data)))
		if !isClaim {
			m.jwts[account] = raw
			continue
		}
		c := parseClaims(raw)
		if !slices.Contains(c.Accounts, account) {
			log.Printf("ERROR: Claims: %s does not list account %s, ignoring it", name, account)
			continue
		}
		m.claims[account] = raw
		if !c.validAt(now) {
			continue
		}
		for _, acc := range c.Accounts {
			if prev, ok := m.covers[acc]; !ok || IssuedAt(prev) < c.IssuedAt {
				m.covers[acc] = raw
			}
		}
	}
	return m, nil
}

// claims is the part of a JWT the syncer reads, without checking the signature;
// nats-server checks that.
type claims struct {
	IssuedAt  int64      `json:"iat"`
	Expires   int64      `json:"exp"`
	NotBefore int64      `json:"nbf"`
	Nats      claimsNats `json:"nats"`
	Accounts  []string   `json:"-"`
}

type claimsNats struct {
	Accounts []string `json:"accounts"`
}

func (c claims) validAt(now time.Time) bool {
	nowSec := now.Unix()
	return (c.NotBefore == 0 || c.NotBefore <= nowSec) && (c.Expires == 0 || nowSec < c.Expires)
}

func parseClaims(token []byte) claims {
	var c claims
	parts := strings.Split(strings.TrimSpace(string(token)), ".")
	if len(parts) != 3 {
		return c
	}
	payload, err := base64.RawURLEncoding.DecodeString(parts[1])
	if err != nil {
		return c
	}
	if json.Unmarshal(payload, &c) != nil {
		return claims{}
	}
	c.Accounts = c.Nats.Accounts
	return c
}

// IssuedAt returns the iat of a JWT without checking its signature; nats-server checks
// that. 0 means the JWT could not be read.
func IssuedAt(token []byte) int64 {
	return parseClaims(token).IssuedAt
}

// deletedBy reports whether claim deletes an account whose JWT is token: the claim was
// issued at or after the JWT, as nats-server decides.
func deletedBy(claim, token []byte) bool {
	if claim == nil {
		return false
	}
	return IssuedAt(token) <= IssuedAt(claim)
}

// sameDir reports whether a and b are the same directory, following links.
func sameDir(a, b string) bool {
	if filepath.Clean(a) == filepath.Clean(b) {
		return true
	}
	ia, errA := os.Stat(a)
	ib, errB := os.Stat(b)
	return errA == nil && errB == nil && os.SameFile(ia, ib)
}

// Prepare mirrors the mount into the resolver directory. Call it only while
// nats-server is stopped. It writes an account JWT unless the resolver directory holds
// a newer one for the account, or a valid delete claim or a tombstone covers it. It
// removes the JWTs that a delete claim covers and, when the mount holds account JWTs,
// those of accounts that left it. Tombstones stay. A missing or empty mount changes
// nothing, so a ConfigMap that is briefly empty doesn't remove every account.
func (s *Syncer) Prepare() error {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.init()
	if sameDir(s.MountDir, s.JWTDir) {
		return nil
	}
	m, err := readMount(s.MountDir, s.now())
	if err != nil || m.empty() {
		return err
	}
	if err := os.MkdirAll(s.JWTDir, 0o755); err != nil { // #nosec G301 -- nats-server must traverse the resolver dir
		return err
	}
	// The server about to start answers anew: forget earlier answers, so Sync sends what
	// Prepare didn't write. Sending a delete claim again is harmless.
	clear(s.applied)
	var copied, kept, removed int
	for _, account := range sortedKeys(m.jwts) {
		token := m.jwts[account]
		name := account + JWTSuffix
		dst := filepath.Join(s.JWTDir, name)
		if deletedBy(m.covers[account], token) || deletedBy(readIfExists(dst+tombstoneSuffix), token) {
			if err := removeIfExists(dst); err != nil {
				return err
			}
			continue
		}
		if live := readIfExists(dst); live != nil && IssuedAt(live) > IssuedAt(token) {
			log.Printf("Claims: kept the newer JWT of account %s in %s; the mount holds an older one", account, s.JWTDir)
			// Sending the older one would only be refused.
			s.applied[name] = sha256.Sum256(token)
			kept++
			continue
		}
		if err := writeFile(dst, token); err != nil {
			return err
		}
		s.applied[name] = sha256.Sum256(token)
		copied++
	}
	entries, err := os.ReadDir(s.JWTDir)
	if err != nil {
		return err
	}
	for _, e := range entries {
		name := e.Name()
		account := strings.TrimSuffix(name, JWTSuffix)
		if e.IsDir() || !strings.HasSuffix(name, JWTSuffix) {
			continue
		}
		if _, ok := m.jwts[account]; ok {
			continue
		}
		path := filepath.Join(s.JWTDir, name)
		covered := deletedBy(m.covers[account], readIfExists(path))
		if len(m.jwts) == 0 && !covered {
			continue
		}
		if err := removeIfExists(path); err != nil {
			return err
		}
		removed++
	}
	s.mount = jwtIats(m)
	log.Printf("Claims: prepared %s from %s before start: written=%d kept_newer=%d removed=%d", s.JWTDir, s.MountDir, copied, kept, removed)
	return nil
}

// Sync sends nats-server the account JWTs and delete claims of the mount that it has
// not answered yet. A claim with no answer (no connection, a timeout) is sent again by
// the next Sync. Call it only while nats-server runs.
func (s *Syncer) Sync(ctx context.Context) (Result, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.init()
	var res Result
	if sameDir(s.MountDir, s.JWTDir) {
		return res, nil
	}
	m, err := readMount(s.MountDir, s.now())
	if err != nil || m.empty() {
		return res, err
	}
	if len(m.jwts) > 0 {
		now := jwtIats(m)
		for account, iat := range s.mount {
			if _, ok := now[account]; ok {
				continue
			}
			// A delete claim issued after the JWT the mount last had deletes the account.
			if c, ok := m.covers[account]; ok && iat <= IssuedAt(c) {
				continue
			}
			// Already deleted natively: the tombstone covers that JWT.
			tomb := readIfExists(filepath.Join(s.JWTDir, account+JWTSuffix+tombstoneSuffix))
			if tomb != nil && iat <= IssuedAt(tomb) {
				continue
			}
			res.Removed = append(res.Removed, account)
		}
		slices.Sort(res.Removed)
		s.mount = now
	}

	// After one claim gets no answer the server is not reachable now; the rest waits for
	// the next Sync instead of a timeout each.
	unreachable := false
	for _, account := range sortedKeys(m.claims) {
		claim := m.claims[account]
		name := account + DeleteClaimSuffix
		sum := sha256.Sum256(claim)
		if s.applied[name] == sum || unreachable {
			continue
		}
		if s.Client == nil {
			s.applied[name] = sum
			s.notApplied(&res, name, account, sum)
			log.Printf("Claims: no system credentials, cannot send the delete claim of account %s", account)
			continue
		}
		reply, err := s.Client.Delete(ctx, claim)
		if err != nil {
			s.logOnce(name, fmt.Sprintf("Claims: delete of account %s not sent, will retry: %v", account, err))
			unreachable = true
			continue
		}
		desc := reply.errorText()
		if strings.Contains(desc, "not yet valid") {
			// Valid later: send it again then.
			s.logOnce(name, fmt.Sprintf("Claims: the delete claim of account %s is not valid yet, will retry", account))
			continue
		}
		delete(s.lastErr, name)
		s.applied[name] = sum
		switch {
		case desc == "":
			log.Printf("Claims: account %s deleted", account)
		case strings.Contains(desc, "re-issued"):
			log.Printf("Claims: account %s was re-issued after its delete claim, delete ignored", account)
		case strings.Contains(desc, "delete must be enabled"):
			s.notApplied(&res, name, account, sum)
			log.Printf("ERROR: Claims: nats-server refused the delete of account %s: %s (set allow_delete: true in the resolver config)", account, desc)
		default:
			// nats-server keeps the account; the restart of a leaf removes it.
			s.notApplied(&res, name, account, sum)
			log.Printf("ERROR: Claims: nats-server refused the delete of account %s: %s", account, desc)
		}
	}

	for _, account := range sortedKeys(m.jwts) {
		token := m.jwts[account]
		name := account + JWTSuffix
		sum := sha256.Sum256(token)
		if s.applied[name] == sum || deletedBy(m.covers[account], token) {
			continue
		}
		if s.Client == nil || unreachable {
			continue
		}
		reply, err := s.Client.Update(ctx, token)
		if err != nil {
			s.logOnce(name, fmt.Sprintf("Claims: update of account %s not sent, will retry: %v", account, err))
			unreachable = true
			continue
		}
		delete(s.lastErr, name)
		// A refused JWT is not sent again until it changes: the answer would be the same.
		s.applied[name] = sum
		if desc := reply.errorText(); desc != "" {
			log.Printf("ERROR: Claims: nats-server refused the JWT of account %s: %s", account, desc)
			continue
		}
		log.Printf("Claims: account %s updated", account)
	}
	return res, nil
}

// notApplied reports a delete claim the server could not apply, once per claim.
func (s *Syncer) notApplied(res *Result, name, account string, sum [32]byte) {
	if s.fallback[name] == sum {
		return
	}
	s.fallback[name] = sum
	res.NotApplied = append(res.NotApplied, account)
}

func (s *Syncer) init() {
	if s.applied == nil {
		s.applied = map[string][32]byte{}
	}
	if s.lastErr == nil {
		s.lastErr = map[string]string{}
	}
	if s.fallback == nil {
		s.fallback = map[string][32]byte{}
	}
}

func (s *Syncer) now() time.Time {
	if s.Now != nil {
		return s.Now()
	}
	return time.Now()
}

func (s *Syncer) logOnce(name, msg string) {
	if s.lastErr[name] == msg {
		return
	}
	s.lastErr[name] = msg
	log.Print(msg)
}

// errorText returns the server's refusal, or "" when the claim was accepted.
func (r *Reply) errorText() string {
	if r == nil {
		return "no answer body"
	}
	if r.Error != nil {
		if r.Error.Description == "" {
			return fmt.Sprintf("error code %d", r.Error.Code)
		}
		return r.Error.Description
	}
	if r.Data == nil {
		return "answer has neither data nor error"
	}
	if r.Data.Code != 0 && r.Data.Code != 200 {
		return fmt.Sprintf("code %d: %s", r.Data.Code, r.Data.Message)
	}
	return ""
}

func jwtIats(m mountFiles) map[string]int64 {
	iats := make(map[string]int64, len(m.jwts))
	for account, token := range m.jwts {
		iats[account] = IssuedAt(token)
	}
	return iats
}

func sortedKeys(m map[string][]byte) []string {
	keys := make([]string, 0, len(m))
	for k := range m {
		keys = append(keys, k)
	}
	slices.Sort(keys)
	return keys
}

func readIfExists(path string) []byte {
	data, err := os.ReadFile(path) // #nosec G304 -- path under the resolver dir
	if err != nil {
		return nil
	}
	return data
}

func removeIfExists(path string) error {
	if err := os.Remove(path); err != nil && !errors.Is(err, os.ErrNotExist) {
		return err
	}
	return nil
}

// writeFile replaces path with data. It writes in place, without a rename, so it also
// works when the resolver dir is a volume mount.
func writeFile(path string, data []byte) error {
	f, err := os.Create(path) // #nosec G304 -- path under the resolver dir
	if err != nil {
		return err
	}
	if _, err := io.Copy(f, strings.NewReader(string(data))); err != nil {
		_ = f.Close()
		return err
	}
	if err := f.Sync(); err != nil {
		_ = f.Close()
		return err
	}
	return f.Close()
}
