// wechat_test.go 钉住应用侧仍然自有的微信语义：入站分类与落盘、文件投递规则、去重与
// 会话路由、唯一出站通路、审批裁决与事件推送、两条启动标记直驱通知，以及 registerHandlers
// 的真实挂点链路（去重→审批→分类→typing→Drive→清理）。
//
// 装配（声明→agents→models→工具面→storage→meditation→注入面）由 assembly.Boot 承担，
// 其核心测试在根包；这里只驱动应用侧运行时，模型回答以脚本替身给出。
package main

import (
	"context"
	"errors"
	"fmt"
	"io"
	"log/slog"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"testing"
	"time"
	"unicode/utf8"

	"github.com/SpellingDragon/tagent/api/durable"
	"github.com/SpellingDragon/tagent/api/event"
	tagentmodel "github.com/SpellingDragon/tagent/api/model"
	"github.com/SpellingDragon/tagent/assembly"
	"github.com/SpellingDragon/tagent/memory"
	"github.com/SpellingDragon/tagent/runtime/task"
	"github.com/SpellingDragon/tagent/runtime/task/approval"
	"github.com/SpellingDragon/wechat-robot-go/wechat"
	"trpc.group/trpc-go/trpc-agent-go/log"
)

// testSessionPrefix 是用例会址的会话前缀：与装配期的会话标签一致。
const testSessionPrefix = "routing-test:tagent:"

func testAddress(chat string) event.Address {
	return event.Address{AgentID: "tagent", SessionID: event.SessionID(testSessionPrefix + chat)}
}

// outboundEvent 是替身通道记录的一笔侧效：类别、目标与正文。
type outboundEvent struct {
	Kind   string
	Target string
	Body   string
}

// mockOutbound 是替身通道：记录每一笔文本/媒体/typing/context-token 接触，不触碰真实微信。
type mockOutbound struct {
	mu        sync.Mutex
	events    []outboundEvent
	tokenText string
	failText  error
}

var _ wechatOutbound = (*mockOutbound)(nil)

func (m *mockOutbound) record(kind, target, body string) {
	m.mu.Lock()
	m.events = append(m.events, outboundEvent{Kind: kind, Target: target, Body: body})
	m.mu.Unlock()
}

func (m *mockOutbound) SendTextToUser(_ context.Context, to, text string) error {
	if m.failText != nil {
		return m.failText
	}
	m.record("text", to, text)
	return nil
}

func (m *mockOutbound) SendImageFromPath(_ context.Context, to, path string) error {
	m.record("image", to, path)
	return nil
}

func (m *mockOutbound) SendVoiceFromPath(_ context.Context, to, path string, _ int) error {
	m.record("voice", to, path)
	return nil
}

func (m *mockOutbound) SendVideoFromPath(_ context.Context, to, path string) error {
	m.record("video", to, path)
	return nil
}

func (m *mockOutbound) SendFileFromPath(_ context.Context, to, path string) error {
	m.record("file", to, path)
	return nil
}

func (m *mockOutbound) StopTyping(_ context.Context, to string) error {
	m.record("stop-typing", to, "")
	return nil
}

func (m *mockOutbound) GetContextToken(string) (string, error) { return m.tokenText, nil }

func (m *mockOutbound) recorded() []outboundEvent {
	m.mu.Lock()
	defer m.mu.Unlock()
	return append([]outboundEvent(nil), m.events...)
}

func (m *mockOutbound) texts() []outboundEvent {
	var out []outboundEvent
	for _, e := range m.recorded() {
		if e.Kind == "text" {
			out = append(out, e)
		}
	}
	return out
}

func (m *mockOutbound) has(kind, target, body string) bool {
	for _, e := range m.recorded() {
		if e.Kind != kind || e.Target != target {
			continue
		}
		if body == "" || strings.Contains(e.Body, body) {
			return true
		}
	}
	return false
}

// fakeDownloader 是入站下载替身：把固定载荷写进 Writer，并记录被调次数。
type fakeDownloader struct {
	payload []byte
	given   error
	mu      sync.Mutex
	calls   int
}

func (d *fakeDownloader) download(w io.Writer) (int64, error) {
	d.mu.Lock()
	d.calls++
	d.mu.Unlock()
	if d.given != nil {
		return 0, d.given
	}
	n, err := w.Write(d.payload)
	return int64(n), err
}

func (d *fakeDownloader) DownloadImageFromItemTo(_ context.Context, _ string, _ *wechat.ImageItem, w io.Writer, _ wechat.DownloadOptions) (int64, error) {
	return d.download(w)
}

func (d *fakeDownloader) DownloadVoiceTo(_ context.Context, _ *wechat.VoiceItem, _ string, w io.Writer, _ wechat.DownloadOptions) (int64, error) {
	return d.download(w)
}

func (d *fakeDownloader) DownloadFileFromItemTo(_ context.Context, _ *wechat.FileItem, _ string, w io.Writer, _ wechat.DownloadOptions) (int64, error) {
	return d.download(w)
}

func (d *fakeDownloader) DownloadVideoFromItemTo(_ context.Context, _ *wechat.VideoItem, _ string, w io.Writer, _ wechat.DownloadOptions) (int64, error) {
	return d.download(w)
}

func (d *fakeDownloader) callCount() int {
	d.mu.Lock()
	defer d.mu.Unlock()
	return d.calls
}

// fakeChannel 是挂点注册用的通道替身：出网侧效、入站钩子与 typing 一并记录。
type fakeChannel struct {
	*mockOutbound
	*fakeDownloader

	mu      sync.Mutex
	handler wechat.MessageHandler
	typing  int
	cdn     string
}

var _ wechatChannel = (*fakeChannel)(nil)

func newFakeChannel() *fakeChannel {
	return &fakeChannel{mockOutbound: &mockOutbound{}, fakeDownloader: &fakeDownloader{}, cdn: "https://cdn.example"}
}

func (f *fakeChannel) OnMessage(handler wechat.MessageHandler) {
	f.mu.Lock()
	f.handler = handler
	f.mu.Unlock()
}

func (f *fakeChannel) SendTyping(_ context.Context, to string) error {
	f.mu.Lock()
	f.typing++
	f.mu.Unlock()
	f.record("typing", to, "")
	return nil
}

func (f *fakeChannel) CDNBaseURL() string { return f.cdn }

func (f *fakeChannel) emit(ctx context.Context, msg *wechat.Message) error {
	f.mu.Lock()
	handler := f.handler
	f.mu.Unlock()
	if handler == nil {
		return errors.New("wechat-test: no inbound handler registered")
	}
	return handler(ctx, msg)
}

func (f *fakeChannel) typingCount() int {
	f.mu.Lock()
	defer f.mu.Unlock()
	return f.typing
}

// routingRig 是一台挂在替身通道上的应用侧运行时：Drive 的模型回答由脚本给出，
// 回答经同一个 sender 端口投递，与核心的路由一致。
type routingRig struct {
	host *hostRuntime
	out  *mockOutbound

	mu       sync.Mutex
	answers  []string
	requests []assembly.InvokeRequest
}

func newRoutingRig(t *testing.T) *routingRig {
	t.Helper()
	t.Setenv("TAGENT_SESSION_ID", "routing-test")

	router, err := NewSessionRouter("tagent", testSessionPrefix)
	if err != nil {
		t.Fatalf("new router: %v", err)
	}
	out := &mockOutbound{}
	receipts := newReceiptBuffer()
	sender := &hostSender{
		bot:          out,
		router:       router,
		typingActive: &sync.Map{},
		inj:          receipts,
		workspaceDir: t.TempDir(),
		longText: func(_ context.Context, chatID, content, _ string) error {
			out.record("long", chatID, fmt.Sprintf("%d bytes", len(content)))
			return nil
		},
	}
	rig := &routingRig{out: out}
	rig.host = &hostRuntime{
		router:   router,
		receipts: receipts,
		sender:   sender,
		seen:     NewSeenStore(t.TempDir(), discardLogger()),
	}
	rig.host.invoke = func(ctx context.Context, req assembly.InvokeRequest) (bool, error) {
		rig.mu.Lock()
		rig.requests = append(rig.requests, req)
		answer := ""
		if len(rig.answers) > 0 {
			answer, rig.answers = rig.answers[0], rig.answers[1:]
		}
		rig.mu.Unlock()
		if answer == "" {
			return false, nil
		}
		return false, sender.Send(ctx, req.Address, answer)
	}
	return rig
}

func (r *routingRig) then(answers ...string) {
	r.mu.Lock()
	r.answers = append(r.answers, answers...)
	r.mu.Unlock()
}

func (r *routingRig) callCount() int {
	r.mu.Lock()
	defer r.mu.Unlock()
	return len(r.requests)
}

func (r *routingRig) recorded() []assembly.InvokeRequest {
	r.mu.Lock()
	defer r.mu.Unlock()
	return append([]assembly.InvokeRequest(nil), r.requests...)
}

func discardLogger() *slog.Logger {
	return slog.New(slog.NewTextHandler(io.Discard, nil))
}

func textMessage(from, text string) *wechat.Message {
	return &wechat.Message{FromUserID: from, ItemList: []wechat.MessageItem{{
		Type:     wechat.ItemTypeText,
		TextItem: &wechat.TextItem{Text: text},
	}}}
}

// wechatDeliveryWindow bounds how long one channel delivery may wait before the lock is read as spanning the turn.
const wechatDeliveryWindow = 5 * time.Second

func waitFor(t *testing.T, what string, cond func() bool) {
	t.Helper()
	deadline := time.Now().Add(5 * time.Second)
	for time.Now().Before(deadline) {
		if cond() {
			return
		}
		time.Sleep(10 * time.Millisecond)
	}
	t.Fatalf("timed out waiting for %s", what)
}

func requestCarries(req assembly.InvokeRequest, body string) bool {
	for _, msg := range req.Input {
		if strings.Contains(msg.Content, body) {
			return true
		}
	}
	return false
}

func TestClassifyInbound(t *testing.T) {
	long := strings.Repeat("字", longTextThreshold+1)
	cases := []struct {
		name      string
		msg       *wechat.Message
		workspace bool
		want      InboundKind
	}{
		{"empty", &wechat.Message{}, true, InboundIgnore},
		{"short", textMessage("u", "hello"), true, InboundShortText},
		{"long with workspace", textMessage("u", long), true, InboundLongText},
		{"long without workspace", textMessage("u", long), false, InboundShortText},
		{"media", &wechat.Message{ItemList: []wechat.MessageItem{{
			Type: wechat.ItemTypeImage, ImageItem: &wechat.ImageItem{MidSize: 10},
		}}}, true, InboundMedia},
	}
	for _, tc := range cases {
		if got := ClassifyInbound(tc.msg, tc.workspace); got != tc.want {
			t.Errorf("%s: ClassifyInbound = %v, want %v", tc.name, got, tc.want)
		}
	}
}

func TestInboundFileSaving(t *testing.T) {
	ws := t.TempDir()
	now := time.Now()

	path, err := buildSavePath(ws, "../../chat", "../../etc/passwd", now)
	if err != nil {
		t.Fatalf("build a traversal path: %v", err)
	}
	base := filepath.Join(ws, uploadsSubdir)
	if !strings.HasPrefix(filepath.Clean(path), base+string(filepath.Separator)) {
		t.Fatalf("path %q escapes the uploads dir %q", path, base)
	}
	if strings.Contains(path, "..") {
		t.Fatalf("path %q retains a traversal segment", path)
	}
	if got := sanitizeName(".."); got != "file" {
		t.Fatalf("sanitizeName(..) = %q, want file", got)
	}

	saved, err := saveInboundFile(ws, "chat-a", "notes.txt", []byte("hello"), now)
	if err != nil {
		t.Fatalf("save an inbound file: %v", err)
	}
	if data, err := os.ReadFile(saved.Path); err != nil || string(data) != "hello" {
		t.Fatalf("saved bytes = %q (err=%v), want hello", data, err)
	}
	if info, err := os.Stat(saved.Path); err != nil || info.Mode().Perm()&0o111 != 0 {
		t.Fatalf("saved file mode = %v (err=%v), want no execute bit", info, err)
	}

	again, err := saveInboundFile(ws, "chat-a", "notes.txt", []byte("hello"), now)
	if err != nil {
		t.Fatalf("save a colliding inbound file: %v", err)
	}
	if again.Path == saved.Path || !strings.HasSuffix(again.Path, "-1.txt") {
		t.Fatalf("collision path = %q, want the -1 suffix beside %q", again.Path, saved.Path)
	}

	if _, err := saveInboundFile(ws, "chat-a", "evil.exe", []byte("MZ"), now); err == nil ||
		!strings.Contains(err.Error(), "可执行文件不允许接收") {
		t.Fatalf("executable intake = %v, want the named refusal", err)
	}
}

func TestIntakeMediaAndLongText(t *testing.T) {
	ws := t.TempDir()
	now := time.Now()
	dl := &fakeDownloader{payload: []byte("PNGDATA")}
	msg := &wechat.Message{FromUserID: "chat-a", ItemList: []wechat.MessageItem{
		{Type: wechat.ItemTypeImage, ImageItem: &wechat.ImageItem{MidSize: 10}},
		{Type: wechat.ItemTypeFile, FileItem: &wechat.FileItem{FileName: "setup.exe"}},
	}}
	outcome := IntakeMedia(context.Background(), dl, "https://cdn", ws, "chat-a", msg, now)
	if len(outcome.Saved) != 1 || outcome.Saved[0].Size != len("PNGDATA") {
		t.Fatalf("intake saved = %+v, want the one image", outcome.Saved)
	}
	if !strings.Contains(outcome.Saved[0].Path, filepath.Join(uploadsSubdir, "chat-a")) {
		t.Fatalf("saved path = %q, want it under uploads/chat-a", outcome.Saved[0].Path)
	}
	if len(outcome.Rejects) != 1 || !strings.Contains(outcome.Rejects[0], "已拒收可执行文件") {
		t.Fatalf("intake rejects = %v, want the executable refusal", outcome.Rejects)
	}

	declared := &fakeDownloader{}
	big := &wechat.Message{ItemList: []wechat.MessageItem{{
		Type: wechat.ItemTypeImage, ImageItem: &wechat.ImageItem{HDSize: maxInboundFileSize + 1},
	}}}
	rejected := IntakeMedia(context.Background(), declared, "https://cdn", ws, "chat-a", big, now)
	if len(rejected.Rejects) != 1 || !strings.Contains(rejected.Rejects[0], "超过大小上限") {
		t.Fatalf("oversize intake rejects = %v", rejected.Rejects)
	}
	if declared.callCount() != 0 {
		t.Fatalf("an oversize item was downloaded %d times, want none", declared.callCount())
	}

	failing := &fakeDownloader{given: errors.New("cdn down")}
	broken := &wechat.Message{ItemList: []wechat.MessageItem{{
		Type: wechat.ItemTypeImage, ImageItem: &wechat.ImageItem{MidSize: 10},
	}}}
	failed := IntakeMedia(context.Background(), failing, "https://cdn", ws, "chat-broken", broken, now)
	if len(failed.Saved) != 0 || len(failed.Rejects) != 1 || !strings.Contains(failed.Rejects[0], "下载失败") {
		t.Fatalf("failed intake = %+v, want the named download refusal", failed)
	}
	if leftovers, _ := filepath.Glob(filepath.Join(ws, uploadsSubdir, "chat-broken", "*")); len(leftovers) != 0 {
		t.Fatalf("a failed download left %v on disk", leftovers)
	}

	long := strings.Repeat("a", longTextThreshold+10)
	saved, inject, err := SaveLongText(ws, "chat-a", long, "input", now)
	if err != nil {
		t.Fatalf("save a long text: %v", err)
	}
	if !strings.Contains(inject, "已存为文件") || !strings.Contains(inject, saved.Path) {
		t.Fatalf("long-text inject = %q, want the saved path", inject)
	}
	composed := ComposeMediaInject(IntakeOutcome{Saved: []SavedFile{saved}, Transcript: "voice text"}, "附言", ws, "chat-a", now)
	for _, want := range []string{"[用户发来附件]", saved.Path, "voice text", "附言"} {
		if !strings.Contains(composed, want) {
			t.Fatalf("media inject = %q, missing %q", composed, want)
		}
	}
}

// TestDedupKeyAndSeenStore 钉住去重键分层、跨重启见集与损坏文件降级。
//
//   - A corrupted seen.json degrades to an empty set instead of panicking.
func TestDedupKeyAndSeenStore(t *testing.T) {
	withClient := textMessage("u", "same")
	withClient.ClientID = "cid-1"
	if got := DedupKey(withClient); got != "cid:cid-1" {
		t.Fatalf("DedupKey with client id = %q, want cid:cid-1", got)
	}
	same := DedupKey(textMessage("u", "same"))
	if same != DedupKey(textMessage("u", "same")) {
		t.Fatal("the same (sender, text) produced two dedup keys")
	}
	if same == DedupKey(textMessage("u", "other")) {
		t.Fatal("distinct bodies collapsed onto one dedup key")
	}
	if !strings.HasPrefix(same, "uid:u#") || len(same) != len("uid:u#")+16 {
		t.Fatalf("text dedup key = %q, want uid:<sender>#<16 hex>", same)
	}

	dir := t.TempDir()
	store := NewSeenStore(dir, discardLogger())
	if !store.CheckAndMark("key-1") {
		t.Fatal("the first admission was refused")
	}
	if store.CheckAndMark("key-1") {
		t.Fatal("the duplicate admission was accepted")
	}
	reloaded := NewSeenStore(dir, discardLogger())
	if reloaded.CheckAndMark("key-1") {
		t.Fatal("dedup identity did not survive the restart")
	}
	if _, err := os.Stat(filepath.Join(dir, "seen.json")); err != nil {
		t.Fatalf("seen.json was not persisted: %v", err)
	}

	corrupt := t.TempDir()
	if err := os.WriteFile(filepath.Join(corrupt, "seen.json"), []byte("{not json"), 0o644); err != nil {
		t.Fatal(err)
	}
	NewSeenStore(corrupt, discardLogger())
	if _, err := os.Stat(filepath.Join(corrupt, "seen.json.corrupt")); err != nil {
		t.Fatalf("the corrupted store was not quarantined: %v", err)
	}
}

func TestSessionRouter(t *testing.T) {
	router, err := NewSessionRouter("tagent", testSessionPrefix)
	if err != nil {
		t.Fatalf("new router: %v", err)
	}
	a, err := router.AddressFor("chat-a")
	if err != nil {
		t.Fatalf("address chat-a: %v", err)
	}
	b, err := router.AddressFor("chat-b")
	if err != nil || a == b {
		t.Fatalf("two chats collapsed onto one address: %v / %v", a, b)
	}
	if again, err := router.AddressFor("chat-a"); err != nil || again != a {
		t.Fatalf("address of one chat is not stable: (%v,%v)", again, err)
	}
	if _, err := router.AddressFor("   "); !errors.Is(err, ErrNoChatAddress) {
		t.Fatalf("blank chat identity = %v, want ErrNoChatAddress", err)
	}
	slash, _ := router.AddressFor("team/alpha")
	escaped, _ := router.AddressFor("team%2Falpha")
	if slash == escaped {
		t.Fatalf("distinct chats collapsed through escaping: %v", slash)
	}
	if _, err := NewSessionRouter("tagent", ""); !errors.Is(err, ErrSessionPrefixMissing) {
		t.Fatalf("empty prefix = %v, want ErrSessionPrefixMissing", err)
	}

	if err := router.Bind(a, "chat-a"); err != nil {
		t.Fatalf("bind chat-a: %v", err)
	}
	if err := router.Bind(a, "chat-b"); !errors.Is(err, ErrTargetRebind) {
		t.Fatalf("rebind = %v, want ErrTargetRebind", err)
	}
	if target, ok := router.Target(a); !ok || target != "chat-a" {
		t.Fatalf("target = (%q,%v), want the first identity", target, ok)
	}
	if _, ok := router.Target(testAddress("never-bound")); ok {
		t.Fatal("an unbound address resolved a target")
	}
	if got := router.BoundAddresses("tagent"); len(got) != 1 || got[0] != a {
		t.Fatalf("bound addresses = %v, want [%v]", got, a)
	}
	if got := router.BoundAddresses("other"); got != nil {
		t.Fatalf("bound addresses of another agent = %v, want nil", got)
	}
	if first, second := router.NextInvocation(a), router.NextInvocation(a); first == second {
		t.Fatalf("two drives minted one invocation: %v", first)
	}
}

func TestFileDeliveryRules(t *testing.T) {
	parent := t.TempDir()
	ws := filepath.Join(parent, "ws")
	if err := os.MkdirAll(filepath.Join(ws, "out"), 0o755); err != nil {
		t.Fatal(err)
	}
	realWS, err := filepath.EvalSymlinks(ws)
	if err != nil {
		t.Fatal(err)
	}
	report := filepath.Join(ws, "report.txt")
	if err := os.WriteFile(report, []byte("r"), 0o644); err != nil {
		t.Fatal(err)
	}
	note := filepath.Join(ws, "out", "note.txt")
	if err := os.WriteFile(note, []byte("n"), 0o644); err != nil {
		t.Fatal(err)
	}
	script := filepath.Join(ws, "run.sh")
	if err := os.WriteFile(script, []byte("#!/bin/sh"), 0o644); err != nil {
		t.Fatal(err)
	}

	outsideDir := t.TempDir()
	outside := filepath.Join(outsideDir, "secret.txt")
	if err := os.WriteFile(outside, []byte("outside"), 0o644); err != nil {
		t.Fatal(err)
	}
	parentEnv := filepath.Join(parent, ".env")
	if err := os.WriteFile(parentEnv, []byte("KEY=val"), 0o600); err != nil {
		t.Fatal(err)
	}
	siblingDir := filepath.Join(parent, "ws-sibling")
	if err := os.MkdirAll(siblingDir, 0o755); err != nil {
		t.Fatal(err)
	}
	sibling := filepath.Join(siblingDir, "leak.txt")
	if err := os.WriteFile(sibling, []byte("sibling"), 0o644); err != nil {
		t.Fatal(err)
	}
	escapeLink := filepath.Join(ws, "escape.txt")
	if err := os.Symlink(outside, escapeLink); err != nil {
		t.Fatal(err)
	}
	envLink := filepath.Join(ws, "envlink.txt")
	if err := os.Symlink(parentEnv, envLink); err != nil {
		t.Fatal(err)
	}

	text := fmt.Sprintf(
		"attach %s, %s, %s, ../.env, ../ws-sibling/leak.txt, /etc/passwd, ./escape.txt, %s, ./envlink.txt, ./out/note.txt, again ./out/note.txt, then ./run.sh",
		outside, parentEnv, report, escapeLink,
	)
	got := classifyFilePaths(text, ws)
	wantReport := filepath.Join(realWS, "report.txt")
	wantNote := filepath.Join(realWS, "out", "note.txt")
	wantScript := filepath.Join(realWS, "run.sh")
	if len(got) != 3 {
		t.Fatalf("candidates = %+v, want only the three workspace files", got)
	}
	if got[0].Path != wantReport || got[1].Path != wantNote {
		t.Fatalf("candidate order = %+v, want [%s, %s]", got, wantReport, wantNote)
	}
	if got[2].Path != wantScript || got[2].Refusal != executableRefusal {
		t.Fatalf("executable candidate = %+v, want the named refusal", got[2])
	}
	if bare := classifyFilePaths("./out/note.txt", ""); len(bare) != 0 {
		t.Fatalf("relative candidate beside no workspace = %+v, want none", bare)
	}
	if noRoot := classifyFilePaths(report, ""); len(noRoot) != 0 {
		t.Fatalf("absolute candidate beside no workspace = %+v, want none", noRoot)
	}
	if missingRoot := classifyFilePaths(report, filepath.Join(parent, "missing")); len(missingRoot) != 0 {
		t.Fatalf("candidate beside missing workspace = %+v, want none", missingRoot)
	}

	ctx := context.Background()
	img := filepath.Join(ws, "x.png")
	if err := os.WriteFile(img, []byte("i"), 0o644); err != nil {
		t.Fatal(err)
	}
	small := filepath.Join(ws, "v.mp3")
	if err := os.WriteFile(small, []byte("v"), 0o644); err != nil {
		t.Fatal(err)
	}
	big := filepath.Join(ws, "big.mp3")
	f, err := os.Create(big)
	if err != nil {
		t.Fatal(err)
	}
	if err := f.Truncate(voiceMaxBytes + 1); err != nil {
		t.Fatal(err)
	}
	f.Close()
	vid := filepath.Join(ws, "v.mp4")
	if err := os.WriteFile(vid, []byte("m"), 0o644); err != nil {
		t.Fatal(err)
	}
	doc := filepath.Join(ws, "d.pdf")
	if err := os.WriteFile(doc, []byte("p"), 0o644); err != nil {
		t.Fatal(err)
	}

	for _, tc := range []struct{ path, kind string }{
		{img, "image"}, {small, "voice"}, {big, "file"}, {vid, "video"}, {doc, "file"},
	} {
		out := &mockOutbound{}
		if err := selectSendFn(filepath.Ext(tc.path))(out, ctx, "chat-a", tc.path); err != nil {
			t.Fatalf("send %s: %v", tc.path, err)
		}
		events := out.recorded()
		if len(events) != 1 || events[0].Kind != tc.kind {
			t.Fatalf("send %s = %+v, want one %s event", tc.path, events, tc.kind)
		}
	}
}

func TestHostSenderIsTheOnlyOutboundPath(t *testing.T) {
	ctx := context.Background()
	router, err := NewSessionRouter("tagent", testSessionPrefix)
	if err != nil {
		t.Fatal(err)
	}
	addr, _ := router.AddressFor("chat-a")
	receipts := newReceiptBuffer()
	out := &mockOutbound{}
	sender := &hostSender{bot: out, router: router, typingActive: &sync.Map{}, inj: receipts, workspaceDir: t.TempDir()}

	if _, err := sender.sendToUser(ctx, sendRequest{addr: addr, triggerSource: sendToolLineage, content: "hi"}); !errors.Is(err, errNoSendTarget) {
		t.Fatalf("unbound send = %v, want errNoSendTarget", err)
	}
	drained := receipts.Drain(addr)
	if len(drained) != 1 || !strings.Contains(drained[0].msg.Content, "no-target") {
		t.Fatalf("unbound receipts = %+v, want one no-target receipt", drained)
	}

	if err := router.Bind(addr, "chat-a"); err != nil {
		t.Fatal(err)
	}
	sender.typingActive.Store("chat-a", time.Now())
	if _, err := sender.sendToUser(ctx, sendRequest{addr: addr, triggerSource: sendToolLineage, content: "hello"}); err != nil {
		t.Fatalf("bound send: %v", err)
	}
	if !out.has("text", "chat-a", "hello") || !out.has("stop-typing", "chat-a", "") {
		t.Fatalf("bound send events = %+v, want text and typing cleanup", out.recorded())
	}
	if _, ok := sender.typingActive.Load("chat-a"); ok {
		t.Fatal("the typing entry survived its delivery")
	}

	out.tokenText = "token-1"
	longCalls := 0
	sender.longText = func(_ context.Context, chatID, content, token string) error {
		longCalls++
		if token != "token-1" {
			t.Errorf("long-text token = %q, want token-1", token)
		}
		out.record("long", chatID, content)
		return nil
	}
	textsBefore := len(out.texts())
	body := strings.Repeat("x", 2001)
	if _, err := sender.sendToUser(ctx, sendRequest{addr: addr, triggerSource: sendToolLineage, content: body}); err != nil {
		t.Fatalf("long send: %v", err)
	}
	if longCalls != 1 || len(out.texts()) != textsBefore {
		t.Fatalf("long send = %d long calls, %d texts after; want one long call and no plain text", longCalls, len(out.texts())-textsBefore)
	}

	out.tokenText = ""
	fresh := strings.Repeat("y", 2500)
	if _, err := sender.sendToUser(ctx, sendRequest{addr: addr, triggerSource: sendToolLineage, content: fresh}); err != nil {
		t.Fatalf("truncated send: %v", err)
	}
	texts := out.texts()
	last := texts[len(texts)-1]
	if !strings.HasSuffix(last.Body, "[Message truncated]") || !strings.HasPrefix(last.Body, strings.Repeat("y", 2000)) {
		t.Fatalf("truncated body = %q, want 2000 bytes plus the marker", last.Body)
	}

	fresh = strings.Repeat("中", 800)
	if _, err := sender.sendToUser(ctx, sendRequest{addr: addr, triggerSource: sendToolLineage, content: fresh}); err != nil {
		t.Fatalf("multibyte truncated send: %v", err)
	}
	texts = out.texts()
	last = texts[len(texts)-1]
	if !utf8.ValidString(last.Body) || !strings.HasSuffix(last.Body, "[Message truncated]") {
		t.Fatalf("multibyte truncated body is not valid UTF-8: %q", last.Body)
	}

	out.failText = errors.New("network down")
	if _, err := sender.sendToUser(ctx, sendRequest{addr: addr, triggerSource: sendToolLineage, content: "fail"}); err == nil {
		t.Fatal("a failed text send reported success")
	}
	drained = receipts.Drain(addr)
	if len(drained) != 1 || !strings.Contains(drained[0].msg.Content, "send-failed") {
		t.Fatalf("failed-send receipts = %+v, want one send-failed receipt", drained)
	}
	out.failText = nil

	emitReceipt(receipts, addr, "send-failed", "ERROR", receiptLineage, "chat-a", "loop-guard")
	if got := receipts.Drain(addr); len(got) != 0 {
		t.Fatalf("receipt lineage emitted recursive receipt: %+v", got)
	}
	for i := 0; i < maxReceiptsPerAddress+10; i++ {
		receipts.InjectInternal(addr, receiptLineage, tagentmodel.Message{Content: fmt.Sprintf("receipt-%d", i)})
	}
	if bounded := receipts.Drain(addr); len(bounded) != maxReceiptsPerAddress {
		t.Fatalf("bounded receipt len = %d, want %d", len(bounded), maxReceiptsPerAddress)
	}

	file := filepath.Join(sender.workspaceDir, "report.txt")
	if err := os.WriteFile(file, []byte("r"), 0o644); err != nil {
		t.Fatal(err)
	}
	if _, err := sender.sendToUser(ctx, sendRequest{addr: addr, triggerSource: sendToolLineage, content: "see " + file}); err != nil {
		t.Fatalf("file send: %v", err)
	}
	if !out.has("file", "chat-a", file) {
		t.Fatalf("file delivery events = %+v, want %s", out.recorded(), file)
	}
}

// TestApprovalGateway covers the approval book rulings, unique request ID prefix matching, strict parsing and whitelist refusal.
func TestApprovalGateway(t *testing.T) {
	ctx := context.Background()
	gateway := newApprovalGateway([]string{"boss"})
	manager := approval.NewApprovalManager(0)
	gateway.BindManager(manager)
	held, err := manager.RequestIn(ctx, event.Address{}, "req-unique", "exec", []byte(`{"cmd":"ls"}`), "critical", "critical", "held critical call")
	if err != nil {
		t.Fatalf("register the held call: %v", err)
	}
	for at, cmd := range []string{"rm -rf a", "rm -rf b"} {
		id := fmt.Sprintf("req-twin-%d", at+1)
		args := []byte(fmt.Sprintf(`{"cmd":%q}`, cmd))
		if _, err := manager.RequestIn(ctx, event.Address{}, id, "exec", args, "critical", "critical", "held critical call"); err != nil {
			t.Fatalf("register %s: %v", id, err)
		}
	}
	if alias, err := manager.RequestIn(ctx, event.Address{}, "req-unique-again", "exec", []byte(`{"cmd":"ls"}`), "critical", "critical", "held critical call"); err != nil || alias.ID != held.ID {
		t.Fatalf("repeat registration = (%+v, %v), want the standing request %s", alias, err, held.ID)
	}
	if handled, _, err := gateway.Resolve("stranger", "approve "+held.ID); !handled || !errors.Is(err, ErrApprovalNotApprover) {
		t.Fatalf("a ruling outside the whitelist = (%v, %v), want ErrApprovalNotApprover", handled, err)
	}
	if handled, _, err := gateway.Resolve("boss", "你好"); handled || err != nil {
		t.Fatalf("a plain chat message = (%v, %v), want it to continue as a chat turn", handled, err)
	}
	for _, phrase := range []string{
		"同意",
		"同意 你的方案",
		"同意 明天继续处理",
		"拒绝 这个建议吧",
		"批准 req-unique 确认通过",
		"approve req-unique extra",
		"approve 单号!",
		"approve ok.",
	} {
		if _, _, ok := parseApprovalReply(phrase); ok {
			t.Fatalf("natural-language phrase %q parsed as an approval ruling", phrase)
		}
		if handled, _, err := gateway.Resolve("boss", phrase); handled || err != nil {
			t.Fatalf("natural-language phrase %q = (%v, %v), want unhandled chat message", phrase, handled, err)
		}
	}
	batchID := "approval-batch-0123456789abcdef-wechat-session:tagent:wxid_123@im.wechat#1#d1"
	if status, tok, ok := parseApprovalReply("approve " + batchID); !ok || status != approval.ApprovalApproved || tok != batchID {
		t.Fatalf("batch approval ID parse = (%v, %q, %v), want ok with full ID", status, tok, ok)
	}
	if handled, _, err := gateway.Resolve("boss", "approve zzzz"); !handled || !errors.Is(err, approval.ErrApprovalNotFound) {
		t.Fatalf("an unknown request ID = (%v, %v), want ErrApprovalNotFound", handled, err)
	}
	if handled, _, err := gateway.Resolve("boss", "approve req-twin"); !handled || !errors.Is(err, ErrApprovalAmbiguous) {
		t.Fatalf("an ambiguous request ID prefix = (%v, %v), want ErrApprovalAmbiguous", handled, err)
	}
	if got := len(manager.Pending()); got != 3 {
		t.Fatalf("pending after refusals = %d, want the three standing questions untouched", got)
	}
	handled, reply, err := gateway.Resolve("boss", "approve "+held.ID[:8])
	if !handled || err != nil || !strings.Contains(reply, "approved") || !strings.Contains(reply, "req-unique") {
		t.Fatalf("the unique ruling = (%v, %q, %v)", handled, reply, err)
	}
	if handled, _, err := gateway.Resolve("boss", "approve "+held.ID); !handled || !errors.Is(err, approval.ErrApprovalNotFound) {
		t.Fatalf("a repeated ruling = (%v, %v), want it refused as decided", handled, err)
	}
	if status, prefix, ok := parseApprovalReply("批准 abcd"); !ok || status != approval.ApprovalApproved || prefix != "abcd" {
		t.Fatalf("Chinese approval = (%v, %q, %v)", status, prefix, ok)
	}
	if status, _, ok := parseApprovalReply("拒绝 abcd"); !ok || status != approval.ApprovalDenied {
		t.Fatalf("Chinese rejection = (%v, %v)", status, ok)
	}
	if _, _, ok := parseApprovalReply("hello"); ok {
		t.Fatal("a plain message parsed as a ruling")
	}
	cliArgs := []byte(`{"cmd":"pwd"}`)
	req, err := manager.RequestIn(ctx, event.Address{}, "req-cli", "exec", cliArgs, "critical", "critical", "held")
	if err != nil {
		t.Fatalf("register for whitelist refusal check: %v", err)
	}
	if handled, _, err := gateway.Resolve("cli", "approve "+req.ID); !handled || !errors.Is(err, ErrApprovalNotApprover) {
		t.Fatalf("non-whitelisted cli identity = (%v, %v), want ErrApprovalNotApprover", handled, err)
	}
	if still := manager.LookupIn(event.Address{}, "exec", approval.ArgsDigest(cliArgs)); still == nil || still.Status != approval.ApprovalPending {
		t.Fatalf("lookup after refused cli ruling = %+v, want pending", still)
	}

	soloGateway := newApprovalGateway([]string{"boss"})
	soloManager := approval.NewApprovalManager(0)
	soloGateway.BindManager(soloManager)
	solo1, err := soloManager.RequestIn(ctx, event.Address{}, "req-solo-1", "exec", []byte(`{"cmd":"id"}`), "high", "r1", "solo 1")
	if err != nil {
		t.Fatalf("register solo1: %v", err)
	}
	if handled, _, err := soloGateway.Resolve("boss", "同意"); handled || err != nil {
		t.Fatalf("bare 同意 with 1 pending = (%v, %v), want unhandled chat message", handled, err)
	}
	if got := soloManager.LookupByID(solo1.ID); got == nil || got.Status != approval.ApprovalPending {
		t.Fatalf("solo1 after bare 同意 = %+v, want pending", got)
	}
	if handled, reply, err := soloGateway.Resolve("boss", "批准"); !handled || err != nil || !strings.Contains(reply, solo1.ID) {
		t.Fatalf("bare 批准 with 1 pending = (%v, %q, %v)", handled, reply, err)
	}
	if got := soloManager.LookupByID(solo1.ID); got == nil || got.Status != approval.ApprovalApproved {
		t.Fatalf("solo1 after 批准 = %+v, want approved", got)
	}
	solo2, err := soloManager.RequestIn(ctx, event.Address{}, "req-solo-2", "exec", []byte(`{"cmd":"uname"}`), "high", "r2", "solo 2")
	if err != nil {
		t.Fatalf("register solo2: %v", err)
	}
	if handled, reply, err := soloGateway.Resolve("boss", "approve"); !handled || err != nil || !strings.Contains(reply, solo2.ID) {
		t.Fatalf("bare approve with 1 pending = (%v, %q, %v)", handled, reply, err)
	}
	if got := soloManager.LookupByID(solo2.ID); got == nil || got.Status != approval.ApprovalApproved {
		t.Fatalf("solo2 after approve = %+v, want approved", got)
	}
	tok1, err := soloManager.RequestIn(ctx, event.Address{}, "req-tok-1", "exec", []byte(`{"cmd":"date"}`), "high", "r3", "tok 1")
	if err != nil {
		t.Fatalf("register tok1: %v", err)
	}
	tok2, err := soloManager.RequestIn(ctx, event.Address{}, "req-tok-2", "exec", []byte(`{"cmd":"env"}`), "high", "r4", "tok 2")
	if err != nil {
		t.Fatalf("register tok2: %v", err)
	}
	if handled, reply, err := soloGateway.Resolve("boss", "批准 "+tok1.ID); !handled || err != nil || !strings.Contains(reply, tok1.ID) {
		t.Fatalf("批准 <token> = (%v, %q, %v)", handled, reply, err)
	}
	if got := soloManager.LookupByID(tok1.ID); got == nil || got.Status != approval.ApprovalApproved {
		t.Fatalf("tok1 after 批准 <token> = %+v, want approved", got)
	}
	if handled, reply, err := soloGateway.Resolve("boss", "拒绝 "+tok2.ID); !handled || err != nil || !strings.Contains(reply, tok2.ID) {
		t.Fatalf("拒绝 <token> = (%v, %q, %v)", handled, reply, err)
	}
	if got := soloManager.LookupByID(tok2.ID); got == nil || got.Status != approval.ApprovalDenied {
		t.Fatalf("tok2 after 拒绝 <token> = %+v, want denied", got)
	}
}

// TestReincarnationNoticePreserved pins the body and marker-driven wakeup of the reincarnation notice.
// - the freshness window decides what a reincarnation is: a marker new at the window is one, a marker older than the window is not (restartDoneFreshWindow)
// - the body keeps its three sections: the [转世通报] opening, the == 元数据 == archive (pid: …) and the scene block, degraded by name when no face reads it
// - the log keeps the [reincarnation] keyword the deployment greps for
// - the consumed marker is renamed only after a successful wake, and a replay after retirement invokes nothing
func TestReincarnationNoticePreserved(t *testing.T) {
	ops := opsNoticeAddress(t)
	dir := t.TempDir()
	notice := writeNoticeMarker(t, dir, "REINCARNATION_NOTICE", "pid: 42\ngen: 2\n")
	if !detectRestartMarker(notice, time.Now()) {
		t.Fatal("a fresh notice was not detected")
	}
	old := time.Now().Add(-2 * restartDoneFreshWindow)
	if err := os.Chtimes(notice, old, old); err != nil {
		t.Fatal(err)
	}
	if detectRestartMarker(notice, time.Now()) {
		t.Fatal("a stale notice was detected as a reincarnation")
	}
	if err := os.Chtimes(notice, time.Now(), time.Now()); err != nil {
		t.Fatal(err)
	}

	logs := captureNoticeLogs(t)
	rig := newNoticeDriveRig(t)
	rig.refuseNext(errors.New("temporary host refusal"))
	injectRestartNotice(noticeOps{address: ops, wake: rig.host}, nil, "tagent", dir, 0)
	if _, err := os.Stat(notice + noticeConsumedSuffix); err == nil {
		t.Fatal("the consumed marker was written after a failed wake")
	}
	if _, err := os.Stat(notice); err != nil {
		t.Fatalf("the source marker disappeared after a failed wake: %v", err)
	}
	failedReq := rig.lastRequest(t)

	injectRestartNotice(noticeOps{address: ops, wake: rig.host}, nil, "tagent", dir, 0)
	okReq := rig.lastRequest(t)
	if okReq.InvocationID != failedReq.InvocationID || okReq.InvocationID == "" {
		t.Fatalf("replayed marker minted different InvocationID: first=%q retry=%q", failedReq.InvocationID, okReq.InvocationID)
	}
	if len(okReq.Input) != 1 {
		t.Fatalf("reincarnation notice input count = %d, want 1", len(okReq.Input))
	}
	for _, want := range []string{"[转世通报]", "== 元数据 ==", "pid: 42", "现场块不可用"} {
		if !strings.Contains(okReq.Input[0].Content, want) {
			t.Fatalf("notice = %q, missing %q", okReq.Input[0].Content, want)
		}
	}
	if !strings.Contains(logs.String(), "[reincarnation]") {
		t.Fatalf("the log carried no [reincarnation] keyword: %s", logs.String())
	}
	if _, err := os.Stat(notice + noticeConsumedSuffix); err != nil {
		t.Fatalf("the consumed marker was not written after successful wake: %v", err)
	}
	injectRestartNotice(noticeOps{address: ops, wake: rig.host}, nil, "tagent", dir, 0)
	if got := rig.turns("[转世通报]"); got != 2 {
		t.Fatalf("consumed notice drove extra turn (total=%d, want 2)", got)
	}

	if got := buildNoticeText(map[string]string{"pid": "1"}, []memory.EventReference{{
		Key: "e1", Type: "action_command", Summary: strings.Repeat("旧", 200), Timestamp: time.Now().UnixMilli(),
	}}, nil); !strings.Contains(got, "断点判定") || !strings.Contains(got, "中断于此") || !strings.Contains(got, "…") {
		t.Fatalf("open-breakpoint notice = %q", got)
	}
	if got := buildNoticeText(nil, nil, errors.New("wal down")); !strings.Contains(got, "NOTICE 档案缺失") || !strings.Contains(got, "wal down") {
		t.Fatalf("degraded notice = %q", got)
	}
	if got := buildNoticeText(map[string]string{}, []memory.EventReference{{Key: "e2", Type: "agent_output", Summary: "done"}}, nil); !strings.Contains(got, "已闭环") {
		t.Fatalf("closed-turn notice = %q", got)
	}
}

// captureNoticeLogs swaps the logger the notice logs through for one the check
// reads, so a keyword the deployment greps for is pinned in the test rather than
// trusted to survive a rewrite.
func captureNoticeLogs(t *testing.T) *strings.Builder {
	t.Helper()
	logs := &strings.Builder{}
	prior := log.Default
	log.Default = noticeLogRecorder{logs: logs}
	t.Cleanup(func() { log.Default = prior })
	return logs
}

// noticeLogRecorder is the logger one check reads: every grade lands in the same
// buffer, so a keyword is found whichever grade carried it.
type noticeLogRecorder struct{ logs *strings.Builder }

func (r noticeLogRecorder) Debug(args ...any)                 { r.line(args...) }
func (r noticeLogRecorder) Debugf(format string, args ...any) { r.linef(format, args...) }
func (r noticeLogRecorder) Info(args ...any)                  { r.line(args...) }
func (r noticeLogRecorder) Infof(format string, args ...any)  { r.linef(format, args...) }
func (r noticeLogRecorder) Warn(args ...any)                  { r.line(args...) }
func (r noticeLogRecorder) Warnf(format string, args ...any)  { r.linef(format, args...) }
func (r noticeLogRecorder) Error(args ...any)                 { r.line(args...) }
func (r noticeLogRecorder) Errorf(format string, args ...any) { r.linef(format, args...) }
func (r noticeLogRecorder) Fatal(args ...any)                 { r.line(args...) }
func (r noticeLogRecorder) Fatalf(format string, args ...any) { r.linef(format, args...) }

func (r noticeLogRecorder) line(args ...any) {
	fmt.Fprintln(r.logs, args...)
}

func (r noticeLogRecorder) linef(format string, args ...any) {
	fmt.Fprintf(r.logs, format, args...)
	r.logs.WriteString("\n")
}

func TestSystemAlertConsumption(t *testing.T) {
	ops := opsNoticeAddress(t)
	dir := t.TempDir()
	alert := writeNoticeMarker(t, dir, "SYSTEM_ALERT", "raw failure")
	rig := newNoticeDriveRig(t)

	rig.refuseNext(errors.New("host down"))
	maybeConsumeSystemAlert(noticeOps{address: ops, wake: rig.host}, dir, 0)
	if _, err := os.Stat(alert + systemAlertConsumedSuffix); err == nil {
		t.Fatal("consumed marker was written after a failed wake")
	}
	firstInv := rig.lastRequest(t).InvocationID

	maybeConsumeSystemAlert(noticeOps{address: ops, wake: rig.host}, dir, 0)
	req := rig.lastRequest(t)
	if req.InvocationID != firstInv {
		t.Fatalf("retry InvocationID = %q, want stable %q", req.InvocationID, firstInv)
	}
	if len(req.Input) != 1 || !strings.Contains(req.Input[0].Content, "raw failure") {
		t.Fatalf("system alert input = %+v, want staged failure", req.Input)
	}
	if _, err := os.Stat(alert + systemAlertConsumedSuffix); err != nil {
		t.Fatalf("consumed marker missing after successful wake: %v", err)
	}
	maybeConsumeSystemAlert(noticeOps{address: ops, wake: rig.host}, dir, 0)
	if got := rig.turns("raw failure"); got != 2 {
		t.Fatalf("consumed alert was re-injected (%d turns, want 2)", got)
	}
}

// opsNoticeAddress is the address the two startup notices are driven at: the
// ops session every chat address of this host is spelled beside.
func opsNoticeAddress(t *testing.T) event.Address {
	t.Helper()
	t.Setenv("TAGENT_SESSION_ID", "routing-test")
	return testAddress("ops")
}

// TestNoticeOpsFixedTarget pins the fixed target of the two startup notices: the ops session address this host declares.
func TestNoticeOpsFixedTarget(t *testing.T) {
	ops := opsNoticeAddress(t)
	dir := t.TempDir()
	writeNoticeMarker(t, dir, "REINCARNATION_NOTICE", "pid: 42\ngen: 2\n")
	writeNoticeMarker(t, dir, "SYSTEM_ALERT", "raw failure")
	rig := newNoticeDriveRig(t)
	app := &wechatApp{cfg: wechatConfig{Entry: "tagent"}, host: rig.host}
	target, scene := app.noticeWiring(nil)

	injectRestartNotice(target, scene, "tagent", dir, 0)
	maybeConsumeSystemAlert(target, dir, 0)

	reqs := rig.allRequests()
	if len(reqs) != 2 {
		t.Fatalf("startup notices drove %d turns, want 2", len(reqs))
	}
	for i, want := range []string{"[转世通报]", "raw failure"} {
		if reqs[i].Address != ops {
			t.Fatalf("notice %d addressed %v, want ops %v", i, reqs[i].Address, ops)
		}
		if !requestCarries(reqs[i], want) {
			t.Fatalf("notice %d missing %q: %+v", i, want, reqs[i].Input)
		}
	}

	t.Run("declared_ops_session_keeps_the_chat_spelling", func(t *testing.T) {
		router, err := NewSessionRouter("tagent", sessionPrefixOf("tagent"))
		if err != nil {
			t.Fatalf("new router: %v", err)
		}
		chat, err := router.AddressFor("wxid_ops")
		if err != nil {
			t.Fatalf("the chat address: %v", err)
		}
		declaring := &wechatApp{cfg: wechatConfig{Entry: "tagent"}, host: &hostRuntime{}}
		declaring.cfg.App.Wechat.OpsSession = "wxid_ops"
		declared, _ := declaring.noticeWiring(nil)
		if declared.address != chat {
			t.Fatalf("the declared ops session = %v, want %v", declared.address, chat)
		}
		if own := opsSessionAddress("tagent", ""); own != ops {
			t.Fatalf("the ops session of a document that declares none = %v, want %v", own, ops)
		}
	})

	t.Run("incomplete_address_refused", func(t *testing.T) {
		err := rig.host.WakeNotice(context.Background(), event.Address{}, "", "reincarnation", tagentmodel.Message{Content: "the notice"})
		if !errors.Is(err, ErrOpsWakeAddressMissing) {
			t.Fatalf("WakeNotice with incomplete address = %v, want ErrOpsWakeAddressMissing", err)
		}
		buf := newReceiptBuffer()
		buf.InjectInternal(event.Address{}, receiptLineage, tagentmodel.Message{Content: "the receipt"})
		if got := buf.Drain(event.Address{}); len(got) != 0 {
			t.Fatalf("unaddressed receipt landed %d entries", len(got))
		}
	})
}

// TestNoticeSymptomOpsWakeupFixedTarget pins that startup notices drive the fixed ops address regardless of chat arrival order.
func TestNoticeSymptomOpsWakeupFixedTarget(t *testing.T) {
	ops := opsNoticeAddress(t)

	t.Run("no user input drives one round", func(t *testing.T) {
		dir := t.TempDir()
		marker := writeNoticeMarker(t, dir, "REINCARNATION_NOTICE", "pid: 42\ngen: 2\n")
		rig := newRoutingRig(t)

		injectRestartNotice(noticeOps{address: ops, wake: rig.host}, nil, "tagent", dir, 0)

		waitFor(t, "the ops session turn", func() bool { return rig.callCount() == 1 })
		req := rig.recorded()[0]
		if req.Address != ops {
			t.Fatalf("the notice drove %v, want the ops session %v", req.Address, ops)
		}
		if req.TriggerSource != "reincarnation" {
			t.Fatalf("round trigger source = %q, want the notice source", req.TriggerSource)
		}
		if !requestCarries(req, "[转世通报]") {
			t.Fatalf("the ops turn carried no notice: %+v", req.Input)
		}
		if got := req.InputMeta[0][event.MetaKeyNoticeSource]; got != "reincarnation" {
			t.Fatalf("notice source handed to the host = %q, want reincarnation", got)
		}
		if _, err := os.Stat(marker + noticeConsumedSuffix); err != nil {
			t.Fatalf("the woken ops turn wrote no consumed marker: %v", err)
		}
	})

	t.Run("arrival_order_does_not_decide_target", func(t *testing.T) {
		ctx := context.Background()
		for _, order := range [][]string{{"chat-a", "chat-b"}, {"chat-b", "chat-a"}} {
			dir := t.TempDir()
			writeNoticeMarker(t, dir, "REINCARNATION_NOTICE", "pid: 42\ngen: 2\n")
			rig := newRoutingRig(t)
			for _, chat := range order {
				rig.then("answer-" + chat)
				if _, err := rig.host.Drive(ctx, inboundMessage{ChatID: chat, Text: "q-" + chat}); err != nil {
					t.Fatalf("drive %s: %v", chat, err)
				}
			}

			injectRestartNotice(noticeOps{address: ops, wake: rig.host}, nil, "tagent", dir, 0)
			waitFor(t, "the ops session turn beside two active sessions", func() bool { return rig.callCount() == 3 })

			for _, req := range rig.recorded() {
				if requestCarries(req, "[转世通报]") && req.Address != ops {
					t.Fatalf("the notice reached %v after arrival order %v, want the ops session %v", req.Address, order, ops)
				}
			}
			if !requestCarries(rig.recorded()[2], "[转世通报]") || rig.recorded()[2].Address != ops {
				t.Fatalf("the third turn = %+v, want the notice at the ops session", rig.recorded()[2])
			}
		}
	})
}

type headerCheckingFactReader struct {
	mu      sync.Mutex
	queries []durable.ScanQuery
	byScope map[durable.Scope][]durable.FactRecord
}

func (f *headerCheckingFactReader) Get(context.Context, durable.Scope, event.EventID) (durable.FactRecord, bool, error) {
	return durable.FactRecord{}, false, errors.New("unexpected full Get")
}

func (f *headerCheckingFactReader) Scan(_ context.Context, q durable.ScanQuery) ([]durable.FactRecord, error) {
	f.mu.Lock()
	f.queries = append(f.queries, q)
	f.mu.Unlock()
	if !q.HeadersOnly {
		return nil, errors.New("expected HeadersOnly=true scan")
	}
	return append([]durable.FactRecord(nil), f.byScope[q.Scope]...), nil
}

// TestNoticeSymptomSceneRealOrDegraded pins bounded HeadersOnly WAL tail reading and named degradation reporting.
func TestNoticeSymptomSceneRealOrDegraded(t *testing.T) {
	ops := opsNoticeAddress(t)

	t.Run("nil_scene_path_absent", func(t *testing.T) {
		app := &wechatApp{cfg: wechatConfig{Entry: "tagent"}, host: &hostRuntime{}}
		for _, host := range []*assembly.Host{nil, {}} {
			target, scene := app.noticeWiring(host)
			if scene == nil {
				t.Fatal("the notices were started beside a nil scene face")
			}
			if target.wake == nil {
				t.Fatal("the notices were started beside no wake path")
			}
			if target.address != ops {
				t.Fatalf("the notices target %v, want ops %v", target.address, ops)
			}
			if _, err := fetchWALTail(context.Background(), scene, "tagent", walTailEventLimit); !errors.Is(err, errSceneUnwired) {
				t.Fatalf("unwired scene read = %v, want errSceneUnwired", err)
			}
		}
	})

	t.Run("headers_only_tail_bounded_and_isolated", func(t *testing.T) {
		base := time.Now().UTC()
		addrTagent := testAddress("chat-a")
		addrOther := event.Address{AgentID: "other-agent", SessionID: "routing-test:other-agent:chat-b"}
		recs := make([]durable.FactRecord, 0, walTailEventLimit+5)
		for i := 0; i < walTailEventLimit+3; i++ {
			recs = append(recs, durable.FactRecord{
				Header: durable.FactHeader{
					ID:        event.EventID(fmt.Sprintf("scene-%02d", i)),
					Scope:     durable.Session(addrTagent),
					Seq:       int64(i + 1),
					Timestamp: base.Add(time.Duration(i) * time.Millisecond),
					Type:      "agent_output",
					Summary:   fmt.Sprintf("the work of %02d", i),
				},
			})
		}
		recs = append(recs, durable.FactRecord{
			Header: durable.FactHeader{
				ID:        "task-record-skip",
				Scope:     durable.Session(addrTagent),
				Seq:       int64(walTailEventLimit + 10),
				Timestamp: base.Add(time.Second),
				Type:      task.TaskRecordFactType,
				Summary:   "internal task record",
			},
		})
		reader := &headerCheckingFactReader{
			byScope: map[durable.Scope][]durable.FactRecord{
				durable.Session(addrTagent): recs,
				durable.Session(addrOther): {{
					Header: durable.FactHeader{
						ID:        "other-99",
						Scope:     durable.Session(addrOther),
						Seq:       1,
						Timestamp: base.Add(2 * time.Second),
						Type:      "agent_output",
						Summary:   "other agent isolated event",
					},
				}},
			},
		}
		refs, err := scanBoundedHeaderTail(context.Background(), reader, []event.Address{addrTagent, addrOther}, "tagent", walTailEventLimit)
		if err != nil {
			t.Fatalf("scanBoundedHeaderTail failed: %v", err)
		}
		if len(reader.queries) != 1 || !reader.queries[0].HeadersOnly {
			t.Fatalf("queries = %+v, want one HeadersOnly scan for tagent", reader.queries)
		}
		if len(refs) != walTailEventLimit {
			t.Fatalf("refs len = %d, want %d", len(refs), walTailEventLimit)
		}
		wantNewest := fmt.Sprintf("the work of %02d", walTailEventLimit+2)
		if refs[0].Summary != wantNewest {
			t.Fatalf("newest ref = %+v, want summary %q", refs[0], wantNewest)
		}
		for _, r := range refs {
			if r.Type == task.TaskRecordFactType || strings.Contains(r.Summary, "other agent") {
				t.Fatalf("unexpected leaked/task record in scene tail: %+v", r)
			}
		}

		dir := t.TempDir()
		writeNoticeMarker(t, dir, "REINCARNATION_NOTICE", "pid: 42\ngen: 2\n")
		rig := newNoticeDriveRig(t)
		byAgent := sceneFace{readAgent: func(ctx context.Context, agentName string, limit int) ([]memory.EventReference, error) {
			return scanBoundedHeaderTail(ctx, reader, []event.Address{addrTagent, addrOther}, event.AgentID(agentName), limit)
		}}
		injectRestartNotice(noticeOps{address: ops, wake: rig.host}, byAgent, "tagent", dir, 0)
		block := rig.lastRequest(t).Input[0].Content
		if strings.Contains(block, "现场块不可用") || !strings.Contains(block, wantNewest) || strings.Contains(block, "other agent isolated event") {
			t.Fatalf("scene block mismatch: %q", block)
		}
		if got := strings.Count(block, "- [evt_"); got != walTailEventLimit {
			t.Fatalf("scene block carried %d events, want %d", got, walTailEventLimit)
		}
	})

	t.Run("degraded_reported_clearly", func(t *testing.T) {
		dir := t.TempDir()
		writeNoticeMarker(t, dir, "REINCARNATION_NOTICE", "pid: 42\ngen: 2\n")
		down := sceneFace{read: func(context.Context, memory.QueryOptions) ([]memory.EventReference, error) {
			return nil, errors.New("wal down")
		}}
		rig := newNoticeDriveRig(t)
		injectRestartNotice(noticeOps{address: ops, wake: rig.host}, down, "tagent", dir, 0)
		req := rig.lastRequest(t)
		for _, want := range []string{"现场块不可用", "wal down"} {
			if !strings.Contains(req.Input[0].Content, want) {
				t.Fatalf("degraded notice = %q, missing %q", req.Input[0].Content, want)
			}
		}
	})
}

// TestRegisteredHandlersDriveTheChannel pins dedup-before-approval, long-text saving and ruling isolation.
func TestRegisteredHandlersDriveTheChannel(t *testing.T) {
	rig := newRoutingRig(t)
	channel := newFakeChannel()
	gateway := newApprovalGateway([]string{"boss"})
	gateway.BindManager(approval.NewApprovalManager(0))
	cfg := WechatAppConfig{WorkspaceDir: t.TempDir()}
	typing := bindChannel(rig.host, channel, cfg)
	registerHandlers(rig.host, channel, gateway, cfg, typing)

	rig.then("answer-a")
	msg := textMessage("chat-a", "hello")
	if err := channel.emit(context.Background(), msg); err != nil {
		t.Fatalf("inbound delivery: %v", err)
	}
	waitFor(t, "the passive answer", func() bool { return channel.has("text", "chat-a", "answer-a") })
	waitFor(t, "typing cleanup", func() bool { return channel.has("stop-typing", "chat-a", "") })
	if channel.typingCount() != 1 || !channel.has("typing", "chat-a", "") {
		t.Fatalf("typing events = %d (%+v), want one start and one stop", channel.typingCount(), channel.recorded())
	}

	if err := channel.emit(context.Background(), msg); err != nil {
		t.Fatalf("duplicate delivery: %v", err)
	}
	if got := rig.callCount(); got != 1 {
		t.Fatalf("duplicate delivery drove %d turns, want one", got)
	}

	rig.then("long-answer")
	long := strings.Repeat("长", longTextThreshold+1)
	if err := channel.emit(context.Background(), textMessage("chat-a", long)); err != nil {
		t.Fatalf("long-text delivery: %v", err)
	}
	waitFor(t, "the long-text answer", func() bool { return channel.has("text", "chat-a", "long-answer") })
	requests := rig.recorded()
	if len(requests) != 2 || !requestCarries(requests[1], "已存为文件") {
		t.Fatalf("long-text request = %+v, want the saved-file inject", requests)
	}
	files, err := filepath.Glob(filepath.Join(cfg.WorkspaceDir, uploadsSubdir, "chat-a", "*"))
	if err != nil || len(files) == 0 {
		t.Fatalf("long-text files = %v (err=%v), want one saved input", files, err)
	}

	gateway.SetSender(channel)
	held, err := gateway.Manager().RequestIn(context.Background(), event.Address{}, "req-hook", "exec", []byte(`{"cmd":"ls"}`), "critical", "critical", "held")
	if err != nil {
		t.Fatalf("register a held call: %v", err)
	}
	approveMsg := textMessage("boss", "approve "+held.ID)
	approveMsg.ClientID = "cid-approve-hook"
	if err := channel.emit(context.Background(), approveMsg); err != nil {
		t.Fatalf("approval delivery: %v", err)
	}
	if !channel.has("text", "boss", "审批已记录") {
		t.Fatalf("approval reply = %+v, want the recorded ruling", channel.texts())
	}
	if got := rig.callCount(); got != 2 {
		t.Fatalf("an approval ruling drove %d model turns, want none", got-2)
	}
	textsBeforeDup := len(channel.texts())
	if err := channel.emit(context.Background(), approveMsg); err != nil {
		t.Fatalf("duplicate approval delivery: %v", err)
	}
	if len(channel.texts()) != textsBeforeDup {
		t.Fatalf("duplicate approval message triggered a second reply: %+v", channel.texts())
	}
}

// TestASecondWechatMessageIsNotHeldByTheChannelLock pins that concurrent deliveries of one chat are not blocked by the intake lock.
func TestASecondWechatMessageIsNotHeldByTheChannelLock(t *testing.T) {
	rig := newRoutingRig(t)
	ctx := context.Background()

	var mu sync.Mutex
	var calls []assembly.InvokeRequest
	entered := make(chan struct{})
	release := make(chan struct{})
	rig.host.invoke = func(ctx context.Context, req assembly.InvokeRequest) (bool, error) {
		mu.Lock()
		calls = append(calls, req)
		index := len(calls)
		mu.Unlock()
		if index == 1 {
			close(entered)
			<-release
		}
		return false, nil
	}

	firstDone := make(chan error, 1)
	go func() {
		_, err := rig.host.Drive(ctx, inboundMessage{ChatID: "chat-a", Text: "第一句"})
		firstDone <- err
	}()
	select {
	case <-entered:
	case <-time.After(wechatDeliveryWindow):
		t.Fatal("the first delivery never reached the host")
	}

	secondDone := make(chan error, 1)
	go func() {
		_, err := rig.host.Drive(ctx, inboundMessage{ChatID: "chat-a", Text: "第二句"})
		secondDone <- err
	}()
	select {
	case err := <-secondDone:
		if err != nil {
			t.Fatalf("the second delivery beside the running turn = %v, want nil", err)
		}
	case <-time.After(wechatDeliveryWindow):
		t.Fatal("the second delivery of one chat waited for the first turn to end")
	}

	close(release)
	select {
	case err := <-firstDone:
		if err != nil {
			t.Fatalf("the first delivery = %v, want nil", err)
		}
	case <-time.After(wechatDeliveryWindow):
		t.Fatal("the first delivery never ended after its turn was released")
	}

	mu.Lock()
	recorded := append([]assembly.InvokeRequest(nil), calls...)
	mu.Unlock()
	if len(recorded) != 2 {
		t.Fatalf("invocations = %d, want 2", len(recorded))
	}
	if !requestCarries(recorded[0], "第一句") || !requestCarries(recorded[1], "第二句") {
		t.Fatalf("requests = %+v, want both messages", recorded)
	}
}

// TestHostDrivesSessionsAndTheActiveChannel pins session isolation, bounded in-memory receipt delivery and single outbound routing.
func TestHostDrivesSessionsAndTheActiveChannel(t *testing.T) {
	rig := newRoutingRig(t)
	ctx := context.Background()
	a, err := rig.host.router.AddressFor("chat-a")
	if err != nil {
		t.Fatal(err)
	}
	b, err := rig.host.router.AddressFor("chat-b")
	if err != nil {
		t.Fatal(err)
	}

	rig.then("answer-a")
	if _, err := rig.host.Drive(ctx, inboundMessage{ChatID: "chat-a", Text: "q-a"}); err != nil {
		t.Fatalf("drive chat-a: %v", err)
	}
	if !rig.out.has("text", "chat-a", "answer-a") {
		t.Fatalf("chat-a answer = %+v", rig.out.recorded())
	}

	rig.then("answer-b")
	if _, err := rig.host.Drive(ctx, inboundMessage{ChatID: "chat-b", Text: "q-b"}); err != nil {
		t.Fatalf("drive chat-b: %v", err)
	}
	if !rig.out.has("text", "chat-b", "answer-b") || rig.out.has("text", "chat-b", "answer-a") {
		t.Fatalf("chat-b deliveries = %+v, want its own answer only", rig.out.recorded())
	}
	requests := rig.recorded()
	if requests[0].Address == requests[1].Address {
		t.Fatalf("two chats collapsed onto one session address: %v", requests[0].Address)
	}

	rig.host.receipts.InjectInternal(a, receiptLineage, tagentmodel.Message{Content: "notice-for-a"})
	rig.then("answer-b2")
	if _, err := rig.host.Drive(ctx, inboundMessage{ChatID: "chat-b", Text: "q-b2"}); err != nil {
		t.Fatalf("drive chat-b again: %v", err)
	}
	if requestCarries(rig.recorded()[2], "notice-for-a") {
		t.Fatal("a receipt addressed to chat-a entered the chat-b request")
	}
	rig.then("answer-a2")
	if _, err := rig.host.Drive(ctx, inboundMessage{ChatID: "chat-a", Text: "q-a2"}); err != nil {
		t.Fatalf("drive chat-a again: %v", err)
	}
	reqA2 := rig.recorded()[3]
	if !requestCarries(reqA2, "notice-for-a") {
		t.Fatal("the receipt did not reach its own session")
	}
	if got := reqA2.InputMeta[0][event.MetaKeyNoticeSource]; got != receiptLineage {
		t.Fatalf("receipt meta source = %q, want %q", got, receiptLineage)
	}
	if _, hasUserSource := reqA2.InputMeta[1][event.MetaKeyNoticeSource]; hasUserSource {
		t.Fatalf("user message carried unexpected notice source meta: %+v", reqA2.InputMeta[1])
	}

	if err := rig.host.sender.Send(ctx, a, "poke-a"); err != nil {
		t.Fatalf("the explicit send: %v", err)
	}
	if !rig.out.has("text", "chat-a", "poke-a") {
		t.Fatalf("the explicit send did not reach chat-a: %+v", rig.out.recorded())
	}
	if rig.out.has("text", "chat-b", "poke-a") {
		t.Fatalf("the chat-a send leaked into chat-b: %+v", rig.out.recorded())
	}
	if b == a {
		t.Fatal("two chats collapsed onto one address")
	}
}

// writeNoticeMarker lands one startup marker the way the restart script writes it.
func writeNoticeMarker(t *testing.T, dir, name, body string) string {
	t.Helper()
	path := filepath.Join(dir, name)
	if err := os.WriteFile(path, []byte(body), 0o644); err != nil {
		t.Fatalf("write the %s marker: %v", name, err)
	}
	return path
}

// noticeDriveRig records host invocations driven by startup notices or chat turns.
type noticeDriveRig struct {
	host *hostRuntime

	mu       sync.Mutex
	requests []assembly.InvokeRequest
	refusal  error
}

// newNoticeDriveRig builds one application runtime for notice wakeup tests.
func newNoticeDriveRig(t *testing.T) *noticeDriveRig {
	t.Helper()
	router, err := NewSessionRouter("tagent", testSessionPrefix)
	if err != nil {
		t.Fatalf("new router: %v", err)
	}
	rig := &noticeDriveRig{}
	rig.host = &hostRuntime{
		router:   router,
		receipts: newReceiptBuffer(),
		seen:     NewSeenStore(t.TempDir(), discardLogger()),
	}
	rig.host.invoke = func(_ context.Context, req assembly.InvokeRequest) (bool, error) {
		rig.mu.Lock()
		defer rig.mu.Unlock()
		rig.requests = append(rig.requests, req)
		if rig.refusal != nil {
			err := rig.refusal
			rig.refusal = nil
			return false, err
		}
		return false, nil
	}
	return rig
}

func (r *noticeDriveRig) refuseNext(err error) {
	r.mu.Lock()
	defer r.mu.Unlock()
	r.refusal = err
}

func (r *noticeDriveRig) turns(body string) int {
	r.mu.Lock()
	defer r.mu.Unlock()
	count := 0
	for _, req := range r.requests {
		if requestCarries(req, body) {
			count++
		}
	}
	return count
}

func (r *noticeDriveRig) allRequests() []assembly.InvokeRequest {
	r.mu.Lock()
	defer r.mu.Unlock()
	return append([]assembly.InvokeRequest(nil), r.requests...)
}

func (r *noticeDriveRig) lastRequest(t *testing.T) assembly.InvokeRequest {
	t.Helper()
	r.mu.Lock()
	defer r.mu.Unlock()
	if len(r.requests) == 0 {
		t.Fatal("the rig drove no turn")
	}
	return r.requests[len(r.requests)-1]
}
