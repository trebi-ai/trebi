package artifacts

import (
	"bytes"
	"context"
	"crypto/sha256"
	"encoding/base64"
	"encoding/hex"
	"encoding/json"
	"errors"
	"io"
	"slices"
	"strings"
	"testing"
	"testing/fstest"
	"time"

	"github.com/trebi-ai/trebi-artifacts/elements"
	"github.com/trebi-ai/trebi/internal/tools"
)

const docManifest = `{"type":"doc"}`

func TestPutDoc(t *testing.T) {
	t.Parallel()
	s := newTestService(t, nil, nil)
	if _, err := putFiles(t, s, PutOpts{Name: "bad", Files: fset("trebi.json", docManifest, "doc.md", "```t-chart\n{}\n```\n")}); err == nil {
		t.Fatal("a block with no id must fail")
	}
	if _, err := putFiles(t, s, PutOpts{Name: "bad", Files: fset("trebi.json", `{"type":"doc","entry":"index.html"}`, "index.html", "x")}); err == nil {
		t.Fatal("an entry that is not .md must fail")
	}
	if _, err := putFiles(t, s, PutOpts{Name: "bad", Kind: KindDoc, Files: fset("doc.md", "x")}); err == nil {
		t.Fatal("a doc with no manifest must fail")
	}
	v := putDoc(t, s, nil, "# Hi\n")
	a, err := s.Get(context.Background(), v.ArtifactID)
	if err != nil || a.Kind != KindDoc || v.Entry != "doc.md" {
		t.Fatalf("doc = %+v %+v %v", a, v, err)
	}
}

func TestAddCommentSends(t *testing.T) {
	t.Parallel()
	s, f, id := docService(t)
	ctx := context.Background()
	c, err := s.AddComment(ctx, nil, CommentOpts{ID: id, Anchor: Anchor{Block: "revenue"}, Text: "Add the source.", Send: true})
	if err != nil {
		t.Fatal(err)
	}
	if c.State != CommentSent || c.ConversationID == "" || c.AuthorKind != AuthorUser || c.Revision != 2 {
		t.Fatalf("comment = %+v", c)
	}
	if len(f.sent) != 1 || !strings.Contains(f.sent[0], "block #revenue") || !strings.Contains(f.sent[0], "Add the source.") ||
		!strings.Contains(f.sent[0], "comment reply plan "+c.ID) {
		t.Fatalf("sent = %q", f.sent)
	}
	if !strings.Contains(f.system[0], "trebi artifact comment reply") {
		t.Fatalf("chat context = %q", f.system)
	}

	agent := &tools.Actor{Kind: OwnerAssistant, Conversation: c.ConversationID}
	r, err := s.AddComment(ctx, agent, CommentOpts{ID: id, ParentID: c.ID, Text: "Done in version 2.", Send: true})
	if err != nil {
		t.Fatal(err)
	}
	if r.AuthorKind != AuthorAgent || r.State != CommentOpen || r.Anchor.Block != "revenue" || len(f.sent) != 1 {
		t.Fatalf("reply = %+v sent %d", r, len(f.sent))
	}
	if _, err := s.AddComment(ctx, nil, CommentOpts{ID: id, ParentID: r.ID, Text: "x"}); err == nil {
		t.Fatal("a reply to a reply must fail")
	}
	for name, o := range map[string]CommentOpts{
		"empty text":  {ID: id, Anchor: Anchor{Block: "revenue"}, Text: " "},
		"no anchor":   {ID: id, Text: "x"},
		"bad anchor":  {ID: id, Anchor: Anchor{Quote: "not here"}, Text: "x"},
		"bad block":   {ID: id, Anchor: Anchor{Block: "nope"}, Text: "x"},
		"bad version": {ID: id, Version: 9, Anchor: Anchor{Block: "revenue"}, Text: "x"},
	} {
		_, err := s.AddComment(ctx, nil, o)
		var inv *InvalidError
		if name == "bad version" {
			if !errors.Is(err, ErrNotFound) {
				t.Errorf("%s: %v", name, err)
			}
		} else if !errors.As(err, &inv) {
			t.Errorf("%s: %v", name, err)
		}
	}
	all, err := s.Comments(ctx, id, CommentFilter{})
	if err != nil || len(all) != 2 || all[1].ParentID != c.ID {
		t.Fatalf("comments = %+v %v", all, err)
	}
}

func TestAddCommentWithoutSend(t *testing.T) {
	t.Parallel()
	s, f, id := docService(t)
	c, err := s.AddComment(context.Background(), nil, CommentOpts{ID: id, Anchor: Anchor{Quote: "Revenue grows"}, Text: "Which quarter?"})
	if err != nil || c.State != CommentOpen || len(f.sent) != 0 {
		t.Fatalf("comment = %+v sent %d err %v", c, len(f.sent), err)
	}
}

func TestCommentOrphaned(t *testing.T) {
	t.Parallel()
	s, _, id := docService(t)
	ctx := context.Background()
	if _, err := s.AddComment(ctx, nil, CommentOpts{ID: id, Anchor: Anchor{Quote: "Costs stay flat"}, Text: "Why?"}); err != nil {
		t.Fatal(err)
	}
	one := 1
	tick(s, time.Hour)
	putDoc(t, s, &one, "# Plan\n\nRevenue grows.\n\n```t-chart #revenue\n{}\n```\n")
	v1, err := s.Comments(ctx, id, CommentFilter{Version: 1})
	if err != nil || len(v1) != 1 || v1[0].Orphaned {
		t.Fatalf("version 1 = %+v %v", v1, err)
	}
	v2, err := s.Comments(ctx, id, CommentFilter{})
	if err != nil || len(v2) != 1 || !v2[0].Orphaned || v2[0].Version != 1 {
		t.Fatalf("newest = %+v %v", v2, err)
	}
}

func TestUpdateCommentStale(t *testing.T) {
	t.Parallel()
	s, _, id := docService(t)
	ctx := context.Background()
	c, err := s.AddComment(ctx, nil, CommentOpts{ID: id, Anchor: Anchor{Block: "revenue"}, Text: "Check."})
	if err != nil {
		t.Fatal(err)
	}
	resolved := CommentResolved
	got, err := s.UpdateComment(ctx, id, c.ID, CommentPatch{State: &resolved}, c.Revision)
	if err != nil || got.State != CommentResolved || got.Revision != c.Revision+1 {
		t.Fatalf("update = %+v %v", got, err)
	}
	if _, err := s.UpdateComment(ctx, id, c.ID, CommentPatch{State: &resolved}, c.Revision); !errors.Is(err, ErrConflict) {
		t.Fatalf("old revision: %v", err)
	}
	bad := CommentState("done")
	if _, err := s.UpdateComment(ctx, id, c.ID, CommentPatch{State: &bad}, 0); err == nil {
		t.Fatal("an unknown state must fail")
	}
	open, err := s.Comments(ctx, id, CommentFilter{State: CommentOpen})
	if err != nil || len(open) != 0 {
		t.Fatalf("open = %+v %v", open, err)
	}
	if _, err := s.UpdateComment(ctx, id, "cmt_none", CommentPatch{State: &resolved}, 0); err == nil {
		t.Fatal("a missing comment must fail")
	}
}

func TestDeleteComment(t *testing.T) {
	t.Parallel()
	s, _, id := docService(t)
	ctx := context.Background()
	c, err := s.AddComment(ctx, nil, CommentOpts{ID: id, Anchor: Anchor{Block: "revenue"}, Text: "Check."})
	if err != nil {
		t.Fatal(err)
	}
	if _, err := s.AddComment(ctx, &tools.Actor{Kind: OwnerAssistant}, CommentOpts{ID: id, ParentID: c.ID, Text: "Ok."}); err != nil {
		t.Fatal(err)
	}
	if err := s.DeleteComment(ctx, id, c.ID); err != nil {
		t.Fatal(err)
	}
	if left, _ := s.Comments(ctx, id, CommentFilter{}); len(left) != 0 {
		t.Fatalf("left = %+v", left)
	}
	if err := s.DeleteComment(ctx, id, c.ID); err == nil {
		t.Fatal("a second delete must fail")
	}
}

func TestCommentsNeedADoc(t *testing.T) {
	t.Parallel()
	s := newTestService(t, mapRuns{}, nil)
	if _, err := put(t, s, Origin{Kind: OriginUser, OwnerKind: OwnerAssistant}, nil, "# x"); err != nil {
		t.Fatal(err)
	}
	var inv *InvalidError
	if _, err := s.Comments(context.Background(), mustID(t, s), CommentFilter{}); !errors.As(err, &inv) {
		t.Fatalf("err = %v", err)
	}
}

func TestBridgeDocCapabilities(t *testing.T) {
	t.Parallel()
	s, b, id, f := docBridge(t)
	tok := s.linker.Mint(Cap{ArtifactID: id, N: 1, Viewer: "owner", Expires: time.Now().Add(time.Hour)})
	ready, err := b.Hello(context.Background(), id, BridgeCall{Cap: tok, Hello: &Hello{V: Protocol, Type: FrameHello, Runtime: "trebi.js/1"}})
	if err != nil || ready.Artifact.Type != "doc" || !slices.Equal(ready.Capabilities, []Capability{CapAssets, CapComments, CapUser}) {
		t.Fatalf("ready = %+v %v", ready, err)
	}

	var u UserGetResult
	res, err := docCall(s, b, id, CapUser, "get", nil)
	if err != nil || json.Unmarshal(res, &u) != nil || u.Role != "owner" || u.Name == "" {
		t.Fatalf("user = %s %v", res, err)
	}

	var c Comment
	res, err = docCall(s, b, id, CapComments, "add", CommentsAddArgs{Anchor: Anchor{Quote: "Revenue grows"}, Text: "Source?", Send: true})
	if err != nil || json.Unmarshal(res, &c) != nil || c.State != CommentSent || len(f.sent) != 1 {
		t.Fatalf("add = %s %v sent %d", res, err, len(f.sent))
	}
	var list CommentsListResult
	res, err = docCall(s, b, id, CapComments, "list", CommentsListArgs{State: CommentSent})
	if err != nil || json.Unmarshal(res, &list) != nil || len(list.Comments) != 1 || list.Comments[0].ID != c.ID {
		t.Fatalf("list = %s %v", res, err)
	}
	if _, err := docCall(s, b, id, CapComments, "add", CommentsAddArgs{Anchor: Anchor{Quote: "absent"}, Text: "x"}); err == nil {
		t.Fatal("an anchor that is not in the doc must fail")
	}
	if _, err := docCall(s, b, id, CapComments, "nope", nil); err == nil {
		t.Fatal("an unknown method must fail")
	}
}

func TestBridgeCommentsNeedDoc(t *testing.T) {
	t.Parallel()
	r := newBridgeRig(t, nil, user, `{"entry":"index.html","capabilities":{"downloads":{}}}`)
	var nd *NotDeclaredError
	_, err := r.request(CapComments, "list", nil)
	mustErrorAs(t, err, &nd)
	_, err = r.request(CapUser, "get", nil)
	mustErrorAs(t, err, &nd)
}

func TestBridgeCommentRate(t *testing.T) {
	t.Parallel()
	s, b, id, _ := docBridge(t)
	for i := range commentsPerMinute + 1 {
		_, err := docCall(s, b, id, CapComments, "add", CommentsAddArgs{Anchor: Anchor{Quote: "Revenue grows"}, Text: "n"})
		var rl *RateLimitError
		if i < commentsPerMinute && err != nil {
			t.Fatalf("comment %d: %v", i, err)
		}
		if i == commentsPerMinute && !errors.As(err, &rl) {
			t.Fatalf("comment %d: want a rate limit, got %v", i, err)
		}
	}
}

func TestPutAssetRefusesMIME(t *testing.T) {
	t.Parallel()
	s, b, id, _ := docBridge(t)
	ctx := context.Background()
	var inv *InvalidError
	if _, err := s.PutAsset(ctx, id, user, "x.html", "text/html", strings.NewReader("<p>")); !errors.As(err, &inv) {
		t.Fatalf("text/html: %v", err)
	}
	if _, err := s.PutAsset(ctx, id, user, "x.png", "image/png", strings.NewReader("")); !errors.As(err, &inv) {
		t.Fatalf("empty: %v", err)
	}
	p, err := s.PutAsset(ctx, id, user, "My Logo!.PNG", "image/png", bytes.NewReader(testPNG(t, 2, 2)))
	if err != nil || !strings.HasPrefix(p, "assets/") || !strings.HasSuffix(p, "-My-Logo.png") {
		t.Fatalf("path = %q %v", p, err)
	}
	again, err := s.PutAsset(ctx, id, user, "My Logo!.PNG", "image/png", bytes.NewReader(testPNG(t, 2, 2)))
	if err != nil || again != p {
		t.Fatalf("the same bytes give the same path: %q %v", again, err)
	}
	a, _ := s.Get(ctx, id)
	if a.LatestVersion != 1 {
		t.Fatalf("latest = %d; a save of the same writer joins version 1", a.LatestVersion)
	}

	// Through the bridge: needs the capability, which this doc declares.
	raw := base64.StdEncoding.EncodeToString(testPNG(t, 3, 3))
	res, err := docCall(s, b, id, CapAssets, "put", AssetsPutArgs{Name: "chart.png", MIME: "image/png", ContentBase64: raw})
	var put AssetsPutResult
	if err != nil || json.Unmarshal(res, &put) != nil || !strings.HasSuffix(put.Path, "-chart.png") {
		t.Fatalf("put = %s %v", res, err)
	}
	if _, err := docCall(s, b, id, CapAssets, "put", AssetsPutArgs{Name: "x", MIME: "text/html", ContentBase64: raw}); !errors.As(err, &inv) {
		t.Fatalf("bridge text/html: %v", err)
	}
	if _, err := docCall(s, b, id, CapAssets, "put", AssetsPutArgs{Name: "x.png", MIME: "image/png", ContentBase64: "***"}); !errors.As(err, &inv) {
		t.Fatalf("bridge base64: %v", err)
	}
	var list AssetsListResult
	res, err = docCall(s, b, id, CapAssets, "list", nil)
	if err != nil || json.Unmarshal(res, &list) != nil || len(list.Assets) != 2 {
		t.Fatalf("list at version 1 = %s %v", res, err)
	}
}

func TestBridgeAssetsNeedCapability(t *testing.T) {
	t.Parallel()
	s := newTestService(t, nil, nil)
	v := putDoc(t, s, nil, "# x\n")
	var nd *NotDeclaredError
	_, err := docCall(s, s.Bridge(nil, nil), v.ArtifactID, CapAssets, "list", nil)
	if !errors.As(err, &nd) {
		t.Fatalf("err = %v", err)
	}
}

func TestOpenLinkDoc(t *testing.T) {
	t.Parallel()
	s, _, id, _ := docBridge(t)
	ctx := context.Background()
	l, err := s.Link(ctx, id, 0, "ui", 0)
	if err != nil || !strings.HasSuffix(l.URL, "/") || l.Entry != "doc.md" {
		t.Fatalf("link = %+v %v", l, err)
	}
	tok := strings.Split(l.URL, "/")[2]
	read := func(p string) (string, string) {
		rc, f, _, err := s.OpenLink(ctx, tok, p, OpenOpts{})
		if err != nil {
			t.Fatalf("%q: %v", p, err)
		}
		defer rc.Close()
		b, _ := io.ReadAll(rc)
		return string(b), f.MIME
	}
	if body, mime := read(""); !strings.Contains(body, "viewer") || mime != "text/html; charset=utf-8" {
		t.Fatalf("root = %q %q", body, mime)
	}
	if body, _ := read("doc.md"); !strings.Contains(body, "Revenue grows") {
		t.Fatalf("doc.md = %q", body)
	}

	// An entry in a folder still opens at the root and answers doc.md.
	v, err := putFiles(t, s, PutOpts{Name: "deep", Files: fset("trebi.json", `{"type":"doc","entry":"notes/a.md"}`, "notes/a.md", "# Deep\n")})
	if err != nil {
		t.Fatal(err)
	}
	l, err = s.Link(ctx, v.ArtifactID, 0, "ui", 0)
	if err != nil || !strings.HasSuffix(l.URL, "/") {
		t.Fatalf("deep link = %+v %v", l, err)
	}
	tok = strings.Split(l.URL, "/")[2]
	if body, _ := read("doc.md"); !strings.Contains(body, "Deep") {
		t.Fatalf("deep doc.md = %q", body)
	}

	// With no library the viewer is missing.
	bare := newTestService(t, nil, nil)
	v = putDoc(t, bare, nil, "# x\n")
	l, _ = bare.Link(ctx, v.ArtifactID, 0, "ui", 0)
	if _, _, _, err := bare.OpenLink(ctx, strings.Split(l.URL, "/")[2], "", OpenOpts{}); !errors.Is(err, ErrNotFound) {
		t.Fatalf("no library: %v", err)
	}
}

func putDoc(t *testing.T, s *Service, base *int, body string) Version {
	t.Helper()
	v, err := putFiles(t, s, PutOpts{Name: "plan", Base: base, Files: fset("trebi.json", docManifest, "doc.md", body)})
	if err != nil {
		t.Fatal(err)
	}
	return v
}

func docService(t *testing.T) (*Service, *fakeCont, string) {
	t.Helper()
	s := newTestService(t, mapRuns{}, nil)
	f := newFakeCont()
	s.WithContinuer(f)
	v := putDoc(t, s, nil, "# Plan\n\nRevenue grows.\n\n```t-chart #revenue\n{}\n```\n\nCosts stay flat.\n")
	return s, f, v.ArtifactID
}

// docBridge is a doc with the assets capability and a bridge over it.
func docBridge(t *testing.T) (*Service, *Bridge, string, *fakeCont) {
	t.Helper()
	s := newTestService(t, mapRuns{}, nil).
		WithElements(testLibrary(t, map[string][]byte{"elements@1/doc.html": []byte("<!doctype html><title>viewer</title>")}))
	f := newFakeCont()
	s.WithContinuer(f)
	v, err := putFiles(t, s, PutOpts{Name: "plan", Files: fset("trebi.json", `{"type":"doc","capabilities":{"assets":{}}}`, "doc.md", "# Plan\n\nRevenue grows.\n")})
	if err != nil {
		t.Fatal(err)
	}
	return s, s.Bridge(nil, nil), v.ArtifactID, f
}

func docCall(s *Service, b *Bridge, id string, c Capability, method string, args any) (json.RawMessage, error) {
	raw, _ := json.Marshal(args)
	if args == nil {
		raw = nil
	}
	tok := s.linker.Mint(Cap{ArtifactID: id, N: 1, Viewer: "owner", Expires: time.Now().Add(time.Hour)})
	res, err := b.Call(context.Background(), id, BridgeCall{Cap: tok,
		Request: &Request{V: Protocol, Type: FrameRequest, ID: "r1", Capability: c, Method: method, Args: raw}})
	return res.Result, err
}

// testLibrary makes a library of trebi-elements with one build, elements@1,
// that holds the files of a fake viewer page. The keys are the paths that the
// fake used: "elements@1/<name>".
func testLibrary(t *testing.T, files map[string][]byte) *elements.Library {
	t.Helper()
	fsys := fstest.MapFS{}
	b := elements.Build{Lib: "elements", Major: "1", Version: "test", Files: map[string]elements.File{}}
	for name, data := range files {
		fsys[name] = &fstest.MapFile{Data: data}
		if file, ok := strings.CutPrefix(name, "elements@1/"); ok {
			sum := sha256.Sum256(data)
			b.Files[file] = elements.File{SHA256: hex.EncodeToString(sum[:]), Size: int64(len(data))}
		}
	}
	raw, err := json.Marshal(b)
	if err != nil {
		t.Fatal(err)
	}
	fsys["elements@1/manifest.json"] = &fstest.MapFile{Data: raw}
	lib, err := elements.New(fsys)
	if err != nil {
		t.Fatal(err)
	}
	return lib
}
