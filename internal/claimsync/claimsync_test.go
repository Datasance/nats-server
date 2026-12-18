package claimsync

import (
	"context"
	"encoding/base64"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"slices"
	"testing"
	"time"
)

// token builds an unsigned JWT-shaped string with the given subject and iat. The
// syncer reads iat only; nats-server checks signatures.
func token(sub string, iat int64) string {
	enc := base64.RawURLEncoding.EncodeToString
	return enc([]byte(`{"alg":"ed25519-nkey"}`)) + "." + enc([]byte(fmt.Sprintf(`{"sub":%q,"iat":%d}`, sub, iat))) + ".sig"
}

// claim builds an unsigned delete claim with the given iat for accounts.
func claim(iat int64, accounts ...string) string {
	enc := base64.RawURLEncoding.EncodeToString
	list, _ := json.Marshal(accounts)
	return enc([]byte(`{"alg":"ed25519-nkey"}`)) + "." + enc([]byte(fmt.Sprintf(`{"sub":"OP","iss":"OP","iat":%d,"nats":{"accounts":%s}}`, iat, list))) + ".sig"
}

func write(t *testing.T, dir, name, data string) {
	t.Helper()
	if err := os.WriteFile(filepath.Join(dir, name), []byte(data), 0o600); err != nil {
		t.Fatal(err)
	}
}

func read(t *testing.T, path string) string {
	t.Helper()
	data, err := os.ReadFile(path)
	if err != nil {
		return ""
	}
	return string(data)
}

func names(t *testing.T, dir string) []string {
	t.Helper()
	entries, err := os.ReadDir(dir)
	if err != nil {
		t.Fatal(err)
	}
	var out []string
	for _, e := range entries {
		out = append(out, e.Name())
	}
	return out
}

type call struct{ kind, payload string }

type fakeClient struct {
	calls   []call
	replies map[string]*Reply // payload -> reply; missing means accepted
	err     error
}

func ok() *Reply {
	return &Reply{Data: &ReplyData{Code: 200}}
}

func refused(desc string) *Reply {
	return &Reply{Error: &ReplyError{Code: 500, Description: desc}}
}

func (f *fakeClient) send(kind string, p []byte) (*Reply, error) {
	f.calls = append(f.calls, call{kind, string(p)})
	if f.err != nil {
		return nil, f.err
	}
	if r, found := f.replies[string(p)]; found {
		return r, nil
	}
	return ok(), nil
}

func (f *fakeClient) Update(_ context.Context, p []byte) (*Reply, error) { return f.send("update", p) }
func (f *fakeClient) Delete(_ context.Context, p []byte) (*Reply, error) { return f.send("delete", p) }

func TestIssuedAt(t *testing.T) {
	if got := IssuedAt([]byte(token("A", 42))); got != 42 {
		t.Fatalf("IssuedAt = %d, want 42", got)
	}
	for _, bad := range []string{"", "a.b", "a.!!!.c", "a." + base64.RawURLEncoding.EncodeToString([]byte("x")) + ".c"} {
		if got := IssuedAt([]byte(bad)); got != 0 {
			t.Fatalf("IssuedAt(%q) = %d, want 0", bad, got)
		}
	}
}

func TestPrepareMirrorsMount(t *testing.T) {
	mount, jwtDir := t.TempDir(), t.TempDir()
	write(t, mount, "AAA.jwt", token("AAA", 10))
	write(t, mount, "BBB.jwt", token("BBB", 10))
	write(t, mount, "CCC.jwt", token("CCC", 10))
	write(t, mount, "CCC.delete-claim", claim(20, "CCC")) // deletes CCC
	write(t, mount, "README", "ignored")
	write(t, jwtDir, "OLD.jwt", token("OLD", 1))        // left the mount
	write(t, jwtDir, "BBB.jwt", token("BBB", 30))       // newer than the mount
	write(t, jwtDir, "CCC.jwt", token("CCC", 5))        // covered by the claim
	write(t, jwtDir, "DDD.jwt.deleted", token("OP", 9)) // tombstone stays
	write(t, mount, "DDD.jwt", token("DDD", 8))         // older than its tombstone
	s := &Syncer{MountDir: mount, JWTDir: jwtDir}
	if err := s.Prepare(); err != nil {
		t.Fatal(err)
	}
	want := []string{"AAA.jwt", "BBB.jwt", "DDD.jwt.deleted"}
	if got := names(t, jwtDir); !slices.Equal(got, want) {
		t.Fatalf("resolver dir = %v, want %v", got, want)
	}
	if got := read(t, filepath.Join(jwtDir, "BBB.jwt")); got != token("BBB", 30) {
		t.Fatal("Prepare replaced a newer JWT with an older one")
	}
}

func TestPrepareEmptyOrMissingMountChangesNothing(t *testing.T) {
	jwtDir := t.TempDir()
	write(t, jwtDir, "AAA.jwt", token("AAA", 1))
	for _, mount := range []string{t.TempDir(), filepath.Join(t.TempDir(), "missing")} {
		s := &Syncer{MountDir: mount, JWTDir: jwtDir}
		if err := s.Prepare(); err != nil {
			t.Fatal(err)
		}
		if got := names(t, jwtDir); !slices.Equal(got, []string{"AAA.jwt"}) {
			t.Fatalf("resolver dir = %v after an empty mount", got)
		}
	}
}

func TestSyncSendsOnlyChanges(t *testing.T) {
	mount, jwtDir := t.TempDir(), t.TempDir()
	write(t, mount, "AAA.jwt", token("AAA", 10))
	write(t, mount, "BBB.jwt", token("BBB", 10))
	fc := &fakeClient{}
	s := &Syncer{MountDir: mount, JWTDir: jwtDir, Client: fc}
	if err := s.Prepare(); err != nil {
		t.Fatal(err)
	}
	if _, err := s.Sync(context.Background()); err != nil {
		t.Fatal(err)
	}
	if len(fc.calls) != 0 {
		t.Fatalf("Sync after Prepare sent %v, want nothing", fc.calls)
	}
	write(t, mount, "BBB.jwt", token("BBB", 11))
	if _, err := s.Sync(context.Background()); err != nil {
		t.Fatal(err)
	}
	if want := []call{{"update", token("BBB", 11)}}; !slices.Equal(fc.calls, want) {
		t.Fatalf("calls = %v, want %v", fc.calls, want)
	}
	if got := read(t, filepath.Join(jwtDir, "BBB.jwt")); got != token("BBB", 10) {
		t.Fatal("Sync wrote to the resolver dir")
	}
}

func TestSyncDeleteClaims(t *testing.T) {
	mount, jwtDir := t.TempDir(), t.TempDir()
	write(t, mount, "AAA.jwt", token("AAA", 10))
	write(t, mount, "BBB.jwt", token("BBB", 10))
	fc := &fakeClient{replies: map[string]*Reply{
		claim(30, "CCC"): refused("jwt was re-issued after the delete"),
	}}
	s := &Syncer{MountDir: mount, JWTDir: jwtDir, Client: fc}
	if err := s.Prepare(); err != nil {
		t.Fatal(err)
	}
	// The Controller deletes BBB: its JWT leaves the bundle and a claim arrives.
	if err := os.Remove(filepath.Join(mount, "BBB.jwt")); err != nil {
		t.Fatal(err)
	}
	write(t, mount, "BBB.delete-claim", claim(20, "BBB"))
	write(t, mount, "CCC.delete-claim", claim(30, "CCC"))
	res, err := s.Sync(context.Background())
	if err != nil {
		t.Fatal(err)
	}
	if len(res.Removed) != 0 || len(res.NotApplied) != 0 {
		t.Fatalf("result = %+v, want nothing left to do", res)
	}
	want := []call{{"delete", claim(20, "BBB")}, {"delete", claim(30, "CCC")}}
	if !slices.Equal(fc.calls, want) {
		t.Fatalf("calls = %v, want %v", fc.calls, want)
	}
	// Answered claims are not sent again.
	if _, err := s.Sync(context.Background()); err != nil {
		t.Fatal(err)
	}
	if len(fc.calls) != 2 {
		t.Fatalf("claims sent again: %v", fc.calls)
	}
}

func TestSyncReportsWhatNeedsARestart(t *testing.T) {
	mount, jwtDir := t.TempDir(), t.TempDir()
	write(t, mount, "AAA.jwt", token("AAA", 10))
	write(t, mount, "BBB.jwt", token("BBB", 10))
	write(t, mount, "CCC.jwt", token("CCC", 10))
	fc := &fakeClient{replies: map[string]*Reply{
		claim(20, "CCC"): refused("delete accounts request by OP failed - delete must be enabled in server config"),
	}}
	s := &Syncer{MountDir: mount, JWTDir: jwtDir, Client: fc}
	if err := s.Prepare(); err != nil {
		t.Fatal(err)
	}
	if err := os.Remove(filepath.Join(mount, "BBB.jwt")); err != nil { // no claim: a plain removal
		t.Fatal(err)
	}
	if err := os.Remove(filepath.Join(mount, "CCC.jwt")); err != nil {
		t.Fatal(err)
	}
	write(t, mount, "CCC.delete-claim", claim(20, "CCC")) // refused: allow_delete false
	res, err := s.Sync(context.Background())
	if err != nil {
		t.Fatal(err)
	}
	if !slices.Equal(res.Removed, []string{"BBB"}) || !slices.Equal(res.NotApplied, []string{"CCC"}) {
		t.Fatalf("result = %+v, want Removed [BBB], NotApplied [CCC]", res)
	}
	// Reported once: a restart must not loop.
	res, err = s.Sync(context.Background())
	if err != nil {
		t.Fatal(err)
	}
	if len(res.Removed)+len(res.NotApplied) != 0 {
		t.Fatalf("second Sync reported %+v again", res)
	}
	// The restart's Prepare drops both from the resolver dir.
	if err := s.Prepare(); err != nil {
		t.Fatal(err)
	}
	if got := names(t, jwtDir); !slices.Equal(got, []string{"AAA.jwt"}) {
		t.Fatalf("resolver dir after restart = %v, want [AAA.jwt]", got)
	}
	// After the restart the claim is sent again and refused again, but asks for no
	// second restart.
	calls := len(fc.calls)
	res, err = s.Sync(context.Background())
	if err != nil {
		t.Fatal(err)
	}
	if len(fc.calls) != calls+1 {
		t.Fatal("claim not sent again after the restart")
	}
	if len(res.Removed)+len(res.NotApplied) != 0 {
		t.Fatalf("Sync after the restart reported %+v: restart loop", res)
	}
}

func TestSyncNoCredentials(t *testing.T) {
	mount, jwtDir := t.TempDir(), t.TempDir()
	write(t, mount, "AAA.jwt", token("AAA", 10))
	s := &Syncer{MountDir: mount, JWTDir: jwtDir}
	if err := s.Prepare(); err != nil {
		t.Fatal(err)
	}
	write(t, mount, "BBB.delete-claim", claim(20, "BBB"))
	res, err := s.Sync(context.Background())
	if err != nil {
		t.Fatal(err)
	}
	if !slices.Equal(res.NotApplied, []string{"BBB"}) {
		t.Fatalf("NotApplied = %v, want [BBB]", res.NotApplied)
	}
}

func TestSyncRetriesUnansweredClaims(t *testing.T) {
	mount, jwtDir := t.TempDir(), t.TempDir()
	write(t, mount, "AAA.jwt", token("AAA", 10))
	fc := &fakeClient{err: errors.New("nats: timeout")}
	s := &Syncer{MountDir: mount, JWTDir: jwtDir, Client: fc}
	if err := s.Prepare(); err != nil {
		t.Fatal(err)
	}
	write(t, mount, "AAA.jwt", token("AAA", 11))
	write(t, mount, "BBB.delete-claim", claim(20, "BBB"))
	write(t, mount, "CCC.delete-claim", claim(21, "CCC"))
	if _, err := s.Sync(context.Background()); err != nil {
		t.Fatal(err)
	}
	if len(fc.calls) != 1 {
		t.Fatalf("calls after a timeout = %v, want only the first", fc.calls)
	}
	fc.err, fc.calls = nil, nil
	if _, err := s.Sync(context.Background()); err != nil {
		t.Fatal(err)
	}
	want := []call{{"delete", claim(20, "BBB")}, {"delete", claim(21, "CCC")}, {"update", token("AAA", 11)}}
	if !slices.Equal(fc.calls, want) {
		t.Fatalf("calls = %v, want %v", fc.calls, want)
	}
}

func TestSyncRefusedJWTNotResent(t *testing.T) {
	mount, jwtDir := t.TempDir(), t.TempDir()
	write(t, mount, "AAA.jwt", token("AAA", 10))
	fc := &fakeClient{replies: map[string]*Reply{
		token("AAA", 5): refused("jwt is older than the stored jwt, it must be re-issued"),
	}}
	s := &Syncer{MountDir: mount, JWTDir: jwtDir, Client: fc}
	if err := s.Prepare(); err != nil {
		t.Fatal(err)
	}
	write(t, mount, "AAA.jwt", token("AAA", 5))
	for range 2 {
		if _, err := s.Sync(context.Background()); err != nil {
			t.Fatal(err)
		}
	}
	if len(fc.calls) != 1 {
		t.Fatalf("calls = %v, want one update", fc.calls)
	}
}

func TestSyncRemovalOfDeletedAccountNeedsNoRestart(t *testing.T) {
	mount, jwtDir := t.TempDir(), t.TempDir()
	write(t, mount, "AAA.jwt", token("AAA", 10))
	write(t, mount, "BBB.jwt", token("BBB", 10))
	s := &Syncer{MountDir: mount, JWTDir: jwtDir, Client: &fakeClient{}}
	if err := s.Prepare(); err != nil {
		t.Fatal(err)
	}
	// nats-server deleted BBB natively earlier; now the stale JWT leaves the mount.
	write(t, jwtDir, "BBB.jwt.deleted", token("OP", 20))
	if err := os.Remove(filepath.Join(mount, "BBB.jwt")); err != nil {
		t.Fatal(err)
	}
	res, err := s.Sync(context.Background())
	if err != nil {
		t.Fatal(err)
	}
	if len(res.Removed) != 0 {
		t.Fatalf("Removed = %v, want none: the tombstone covers BBB", res.Removed)
	}
}

func TestClaimsMatchListedAccounts(t *testing.T) {
	mount, jwtDir := t.TempDir(), t.TempDir()
	write(t, mount, "AAA.jwt", token("AAA", 10))
	write(t, mount, "BBB.jwt", token("BBB", 10))
	write(t, mount, "CCC.jwt", token("CCC", 10))
	write(t, mount, "AAA.delete-claim", claim(20, "AAA", "BBB")) // covers two accounts
	write(t, mount, "CCC.delete-claim", claim(20, "ZZZ"))        // misnamed: ignored
	s := &Syncer{MountDir: mount, JWTDir: jwtDir}
	if err := s.Prepare(); err != nil {
		t.Fatal(err)
	}
	if got := names(t, jwtDir); !slices.Equal(got, []string{"CCC.jwt"}) {
		t.Fatalf("resolver dir = %v, want [CCC.jwt]", got)
	}
}

func TestClaimValidityWindow(t *testing.T) {
	mount, jwtDir := t.TempDir(), t.TempDir()
	write(t, mount, "AAA.jwt", token("AAA", 10))
	write(t, mount, "BBB.jwt", token("BBB", 10))
	enc := base64.RawURLEncoding.EncodeToString
	expired := enc([]byte(`{}`)) + "." + enc([]byte(`{"iat":20,"exp":30,"nats":{"accounts":["AAA"]}}`)) + ".sig"
	future := enc([]byte(`{}`)) + "." + enc([]byte(`{"iat":20,"nbf":5000,"nats":{"accounts":["BBB"]}}`)) + ".sig"
	write(t, mount, "AAA.delete-claim", expired)
	write(t, mount, "BBB.delete-claim", future)
	s := &Syncer{MountDir: mount, JWTDir: jwtDir, Now: func() time.Time { return time.Unix(100, 0) }}
	if err := s.Prepare(); err != nil {
		t.Fatal(err)
	}
	if got := names(t, jwtDir); !slices.Equal(got, []string{"AAA.jwt", "BBB.jwt"}) {
		t.Fatalf("resolver dir = %v: claims outside their validity deleted accounts", got)
	}
}

func TestSyncRetriesNotYetValidClaim(t *testing.T) {
	mount, jwtDir := t.TempDir(), t.TempDir()
	write(t, mount, "AAA.jwt", token("AAA", 10))
	fc := &fakeClient{replies: map[string]*Reply{claim(20, "BBB"): refused("delete claim is not yet valid")}}
	s := &Syncer{MountDir: mount, JWTDir: jwtDir, Client: fc}
	if err := s.Prepare(); err != nil {
		t.Fatal(err)
	}
	write(t, mount, "BBB.delete-claim", claim(20, "BBB"))
	for range 2 {
		res, err := s.Sync(context.Background())
		if err != nil {
			t.Fatal(err)
		}
		if len(res.NotApplied) != 0 {
			t.Fatalf("NotApplied = %v for a claim valid later", res.NotApplied)
		}
	}
	if len(fc.calls) != 2 {
		t.Fatalf("calls = %d, want the claim sent at each sync", len(fc.calls))
	}
}

func TestSyncOtherRefusalNeedsRestart(t *testing.T) {
	mount, jwtDir := t.TempDir(), t.TempDir()
	write(t, mount, "AAA.jwt", token("AAA", 10))
	fc := &fakeClient{replies: map[string]*Reply{claim(20, "AAA"): refused("delete accounts request by OP failed - not trusted")}}
	s := &Syncer{MountDir: mount, JWTDir: jwtDir, Client: fc}
	if err := s.Prepare(); err != nil {
		t.Fatal(err)
	}
	write(t, mount, "AAA.delete-claim", claim(20, "AAA"))
	res, err := s.Sync(context.Background())
	if err != nil {
		t.Fatal(err)
	}
	if !slices.Equal(res.NotApplied, []string{"AAA"}) {
		t.Fatalf("NotApplied = %v, want [AAA]", res.NotApplied)
	}
}

func TestOldClaimDoesNotHideRemoval(t *testing.T) {
	mount, jwtDir := t.TempDir(), t.TempDir()
	write(t, mount, "AAA.jwt", token("AAA", 10))
	write(t, mount, "BBB.jwt", token("BBB", 30))          // re-issued after the claim
	write(t, mount, "BBB.delete-claim", claim(20, "BBB")) // older claim stays
	s := &Syncer{MountDir: mount, JWTDir: jwtDir, Client: &fakeClient{}}
	if err := s.Prepare(); err != nil {
		t.Fatal(err)
	}
	if err := os.Remove(filepath.Join(mount, "BBB.jwt")); err != nil {
		t.Fatal(err)
	}
	res, err := s.Sync(context.Background())
	if err != nil {
		t.Fatal(err)
	}
	if !slices.Equal(res.Removed, []string{"BBB"}) {
		t.Fatalf("Removed = %v, want [BBB]", res.Removed)
	}
}

func TestOnlyClaimsInMount(t *testing.T) {
	mount, jwtDir := t.TempDir(), t.TempDir()
	write(t, jwtDir, "AAA.jwt", token("AAA", 10))
	write(t, jwtDir, "BBB.jwt", token("BBB", 10))
	write(t, mount, "AAA.delete-claim", claim(20, "AAA"))
	fc := &fakeClient{}
	s := &Syncer{MountDir: mount, JWTDir: jwtDir, Client: fc}
	if err := s.Prepare(); err != nil {
		t.Fatal(err)
	}
	if got := names(t, jwtDir); !slices.Equal(got, []string{"BBB.jwt"}) {
		t.Fatalf("resolver dir = %v, want [BBB.jwt]", got)
	}
	if _, err := s.Sync(context.Background()); err != nil {
		t.Fatal(err)
	}
	if len(fc.calls) != 1 || fc.calls[0].kind != "delete" {
		t.Fatalf("calls = %v, want the delete claim", fc.calls)
	}
}

func TestSameDirViaSymlink(t *testing.T) {
	jwtDir := t.TempDir()
	link := filepath.Join(t.TempDir(), "mount")
	if err := os.Symlink(jwtDir, link); err != nil {
		t.Fatal(err)
	}
	write(t, jwtDir, "AAA.jwt", token("AAA", 10))
	s := &Syncer{MountDir: link, JWTDir: jwtDir, Client: &fakeClient{}}
	if err := s.Prepare(); err != nil {
		t.Fatal(err)
	}
	if _, err := s.Sync(context.Background()); err != nil {
		t.Fatal(err)
	}
	if got := names(t, jwtDir); !slices.Equal(got, []string{"AAA.jwt"}) {
		t.Fatalf("resolver dir = %v", got)
	}
}
