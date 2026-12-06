package artifacts

import (
	"context"
	"encoding/base64"
	"encoding/json"
	"errors"
	"os"
	"path/filepath"
	"regexp"
	"strings"
	"testing"
	"time"

	"github.com/trebi-ai/trebi/internal/artifacts/sharetest"
	"github.com/trebi-ai/trebi/internal/cloudlink"
	"github.com/trebi-ai/trebi/internal/secrets"
)

var generatedRE = regexp.MustCompile(`^[a-z]+(-[a-z]+){3}-[0-9]{2}$`)

func TestGeneratePassword(t *testing.T) {
	t.Parallel()
	var words []string
	seen := map[string]bool{}
	wordRE := regexp.MustCompile(`^[a-z]{3,6}$`)
	for _, line := range strings.Split(shareWords, "\n") {
		if line == "" || strings.HasPrefix(line, "#") {
			continue
		}
		expectTrue(t, wordRE.MatchString(line), "word %q", line)
		expectTrue(t, !seen[line], "word %q is twice in the list", line)
		seen[line] = true
		words = append(words, line)
	}
	expectTrue(t, len(words) >= 1024, "the list has %d words", len(words))
	got := map[string]bool{}
	for range 100 {
		pw, err := GeneratePassword()
		mustNoErr(t, err)
		expectTrue(t, generatedRE.MatchString(pw), pw)
		parts := strings.Split(pw, "-")
		for _, w := range parts[:4] {
			expectTrue(t, seen[w], "word %q of %s is not in the list", w, pw)
		}
		got[pw] = true
	}
	expectEqual(t, 100, len(got), "each password is new")
}

func TestSharePasswordAddGenerates(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	r := newShareRig(t, dealsManifest)
	r.cloud.SetGrant(false, false)
	pw, err := r.pw.Add(ctx, " Clients ", "")
	mustNoErr(t, err, "a saved password needs no cloud link")
	expectEqual(t, "Clients", pw.Name)
	expectTrue(t, strings.HasPrefix(pw.ID, "spw_"), pw.ID)
	v, err := r.pw.Reveal(ctx, "clients")
	mustNoErr(t, err)
	expectTrue(t, generatedRE.MatchString(string(v)), "generated value %q", v)
	raw, err := os.ReadFile(filepath.Join(string(r.dir), "share_password_"+pw.ID))
	mustNoErr(t, err)
	expectEqual(t, string(v), string(raw), "the value is a secret file")
	expectEqual(t, 0, r.cloud.PasswordCreates(), "add does not call the cloud")
	expectEqual(t, 1, eventCount(t, r.s, "share_password.created"))

	_, err = r.pw.Add(ctx, "CLIENTS", "plum-orbit-carpet-41")
	expectTrue(t, errors.Is(err, ErrPasswordNameTaken), "a name with another case is taken: %v", err)
	var inv *InvalidError
	_, err = r.pw.Add(ctx, "Team", "short")
	mustErrorAs(t, err, &inv)
	expectEqual(t, "password", inv.Fields[0].Field)
	_, err = r.pw.Add(ctx, "bad\tname", "")
	mustErrorAs(t, err, &inv)
	expectEqual(t, "name", inv.Fields[0].Field)

	list, err := r.pw.List(ctx)
	mustNoErr(t, err)
	expectEqual(t, 1, len(list))
	b, err := json.Marshal(list[0])
	mustNoErr(t, err)
	expectTrue(t, !strings.Contains(string(b), string(v)), "the JSON never has the value: %s", b)
}

func TestShareSavedPassword(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	r := newShareRig(t, dealsManifest)
	pw, err := r.pw.Add(ctx, "Clients", "plum-orbit-carpet-41")
	mustNoErr(t, err)

	sh := r.share(t, ShareOpts{Access: AccessSaved, SavedPassword: "clients"})
	expectEqual(t, AccessSaved, sh.Access)
	expectEqual(t, pw.ID, sh.PasswordID)
	expectEqual(t, "Clients", sh.PasswordName)
	expectEqual(t, 1, r.cloud.PasswordCreates(), "the first use makes the cloud row")
	value, _ := r.cloud.Password("pw_1")
	expectEqual(t, "plum-orbit-carpet-41", value)
	req := r.cloud.Creates()[0]
	expectEqual(t, cloudlink.ShareAuth{Kind: cloudlink.ShareAuthSaved, PasswordID: "pw_1"}, req.Auth)
	expectEqual(t, "", req.Password)
	got, err := r.shares.Get(ctx, r.id)
	mustNoErr(t, err)
	expectEqual(t, "Clients", got.PasswordName, "the read joins the name")

	second := putSaved(t, r, "second", "Clients")
	expectEqual(t, 1, r.cloud.PasswordCreates(), "a second share uses the same cloud row")
	expectEqual(t, "pw_1", r.cloud.Creates()[1].Auth.PasswordID)
	pw, err = r.pw.Get(ctx, pw.ID)
	mustNoErr(t, err)
	expectEqual(t, 2, pw.UsedBy)

	r.cloud.ForgetPasswords()
	mustNoErr(t, r.shares.Sync(ctx, second))
	expectEqual(t, 2, r.cloud.PasswordCreates(), "an unknown cloud row is made again once")
	ups := r.cloud.Updates()
	expectEqual(t, "pw_2", ups[len(ups)-1].Auth.PasswordID)
	mustNoErr(t, r.shares.Sync(ctx, r.id))
	expectEqual(t, 2, r.cloud.PasswordCreates(), "the next share uses the new row")

	pwAccess := AccessPassword
	horse := "correct horse"
	got, err = r.shares.Update(ctx, r.id, SharePatch{Access: &pwAccess, Password: &horse}, 0)
	mustNoErr(t, err)
	expectEqual(t, "", got.PasswordID, "a change to a one-time password drops the saved password")
	pw, err = r.pw.Get(ctx, pw.ID)
	mustNoErr(t, err)
	expectEqual(t, 1, pw.UsedBy)
}

func TestSharePasswordChangeRotates(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	r := newShareRig(t, dealsManifest)
	pw, err := r.pw.Add(ctx, "Clients", "plum-orbit-carpet-41")
	mustNoErr(t, err)
	r.share(t, ShareOpts{Access: AccessSaved, SavedPassword: "Clients"})
	second := putSaved(t, r, "second", "Clients")
	before := eventCount(t, r.s, "artifact_share.updated")

	name := "Customers"
	renamed, err := r.pw.Change(ctx, "clients", SharePasswordPatch{Name: &name}, pw.Revision)
	mustNoErr(t, err)
	expectEqual(t, "Customers", renamed.Name)
	expectEqual(t, 1, renamed.PasswordVersion, "a rename keeps the value")
	_, err = r.pw.Change(ctx, pw.ID, SharePasswordPatch{Name: &name}, pw.Revision)
	expectTrue(t, errors.Is(err, ErrConflict), "stale revision: %v", err)

	r.cloud.SetPasswordErr(&cloudlink.APIError{Status: 503, Code: "unavailable", Message: "down"})
	next := "fig-lamp-river-hill-07"
	_, err = r.pw.Change(ctx, pw.ID, SharePasswordPatch{Password: &next}, 0)
	expectTrue(t, err != nil, "a cloud error fails the change")
	v, err := r.pw.Reveal(ctx, pw.ID)
	mustNoErr(t, err)
	expectEqual(t, "plum-orbit-carpet-41", string(v), "on a cloud error the old value stays")
	r.cloud.SetPasswordErr(nil)

	changed, err := r.pw.Change(ctx, pw.ID, SharePasswordPatch{Password: &next}, 0)
	mustNoErr(t, err)
	expectEqual(t, 2, changed.PasswordVersion)
	v, err = r.pw.Reveal(ctx, pw.ID)
	mustNoErr(t, err)
	expectEqual(t, next, string(v))
	cloudValue, _ := r.cloud.Password("pw_1")
	expectEqual(t, next, cloudValue)
	for _, id := range []string{r.id, second} {
		got, err := r.shares.Get(ctx, id)
		mustNoErr(t, err)
		expectEqual(t, 2, got.PasswordVersion, "share %s gets the new password version", id)
		expectEqual(t, int64(2), got.Revision, "share %s gets a new revision", id)
	}
	expectEqual(t, before+2, eventCount(t, r.s, "artifact_share.updated"), "one event for each share")
	expectEqual(t, 2, eventCount(t, r.s, "share_password.updated"), "the rename and the change; a failed change emits nothing")

	r.cloud.SetGrant(false, false)
	_, err = r.pw.Change(ctx, pw.ID, SharePasswordPatch{Password: &next}, 0)
	expectTrue(t, errors.Is(err, cloudlink.ErrNotLinked), "a used password needs the link: %v", err)
}

func TestSharePasswordDeleteInUse(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	r := newShareRig(t, dealsManifest)
	pw, err := r.pw.Add(ctx, "Clients", "plum-orbit-carpet-41")
	mustNoErr(t, err)
	r.share(t, ShareOpts{Access: AccessSaved, SavedPassword: "Clients"})
	expectTrue(t, errors.Is(r.pw.Delete(ctx, "Clients"), ErrPasswordInUse), "a used password stays")

	mustNoErr(t, r.shares.Stop(ctx, r.id))
	mustNoErr(t, r.pw.Delete(ctx, "Clients"))
	_, err = r.pw.Get(ctx, pw.ID)
	expectTrue(t, errors.Is(err, ErrNotFound), "the row is gone: %v", err)
	_, err = os.Stat(filepath.Join(string(r.dir), "share_password_"+pw.ID))
	expectTrue(t, os.IsNotExist(err), "the secret file is gone: %v", err)
	_, known := r.cloud.Password("pw_1")
	expectTrue(t, !known, "the cloud row is gone")
	expectEqual(t, 1, eventCount(t, r.s, "share_password.deleted"))
}

// putSaved saves a small page in ws1 and shares it with a saved password.
func putSaved(t *testing.T, r *shareRig, name, saved string) string {
	t.Helper()
	ctx := context.Background()
	v, err := r.s.Put(ctx, PutOpts{Workspace: "ws1", Name: name, Origin: Origin{Kind: OriginUser, OwnerKind: OwnerAssistant},
		Files: fset("index.html", "<p>"+name+"</p>")})
	mustNoErr(t, err)
	_, err = r.shares.Share(ctx, ShareOpts{ArtifactID: v.ArtifactID, Access: AccessSaved, SavedPassword: saved})
	mustNoErr(t, err)
	return v.ArtifactID
}

// shareSavedSession is share-saved-session.v1.json: two shares of one
// machine that use one saved password. Blobs maps a sha256 to the base64 bytes.
type shareSavedSession struct {
	Password        string                         `json:"password"`
	PasswordRequest cloudlink.SharePasswordRequest `json:"password_request"`
	Shares          []cloudlink.ShareRequest       `json:"shares"`
	Blobs           map[string]string              `json:"blobs"`
	NewPassword     string                         `json:"new_password"`
}

// TestShareSavedSessionFixture writes two shares with one saved password and
// compares them with the cloudlink fixture that trebi-cloud replays. Run it
// with -update to write the fixture.
func TestShareSavedSessionFixture(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	now := time.Date(2026, 12, 6, 12, 0, 0, 0, time.UTC)
	s := newTestService(t, mapRuns{}, nil)
	s.now = func() time.Time { return now }
	cloud := sharetest.New()
	shares := NewShares(s.st, s, cloud)
	shares.now = s.now
	pws := NewSharePasswords(shares, secrets.Dir(t.TempDir()))
	shares.WithPasswords(pws)
	const password, newPassword = "plum-orbit-carpet-41", "fig-lamp-river-hill-07"
	_, err := pws.Add(ctx, "Clients", password)
	mustNoErr(t, err)

	var ids []string
	for _, name := range []string{"pricing", "roadmap"} {
		v, err := putFiles(t, s, PutOpts{Name: name, Title: strings.ToUpper(name[:1]) + name[1:], Files: fset("index.html", "<h1>"+name+"</h1>")})
		mustNoErr(t, err)
		_, err = shares.Share(ctx, ShareOpts{ArtifactID: v.ArtifactID, Access: AccessSaved, SavedPassword: "Clients"})
		mustNoErr(t, err)
		ids = append(ids, v.ArtifactID)
	}
	got := shareSavedSession{Password: password, PasswordRequest: cloudlink.SharePasswordRequest{Password: password},
		Shares: cloud.Creates(), Blobs: map[string]string{}, NewPassword: newPassword}
	for i := range got.Shares {
		expectEqual(t, "pw_1", got.Shares[i].Auth.PasswordID)
		got.Shares[i].Auth.PasswordID = "" // the replay puts the id that the cloud gives
	}
	for _, sha := range cloud.TakePuts() {
		b, _ := cloud.Blob(sha)
		got.Blobs[sha] = base64.StdEncoding.EncodeToString(b)
	}
	raw, err := json.MarshalIndent(got, "", "  ")
	mustNoErr(t, err)
	// The ids are random. Fixed values keep the fixture stable.
	text := strings.NewReplacer(ids[0], "art_01ja4000000000000000000011", ids[1], "art_01ja4000000000000000000012").Replace(string(raw)) + "\n"
	path := filepath.Join("..", "cloudlink", "testdata", "contract", "share-saved-session.v1.json")
	if *updateShareSession {
		mustNoErr(t, os.WriteFile(path, []byte(text), 0o600))
	}
	want, err := os.ReadFile(path)
	mustNoErr(t, err)
	if string(want) != text {
		t.Fatalf("share-saved-session.v1.json is out of date; run go test ./internal/artifacts -run TestShareSavedSessionFixture -update\n%s", text)
	}
	expectTrue(t, strings.Count(text, `"kind": "saved"`) == 2, "both shares use the saved password")
	expectTrue(t, !strings.Contains(text, `"password_id"`), "the fixture has no cloud id")
}
