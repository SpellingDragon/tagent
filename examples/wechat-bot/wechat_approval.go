// wechat_approval.go 是微信审批面：审批请求经微信下发、审批裁决按白名单解析，
// 并绑定 assembly.Host.Approvals() 返回的宿主唯一受围栏审批账本。审批的传输是微信语义，
// 裁决语义仍由核心的 approval 插件与治理策略决定，应用侧不自建第二份账本。
package main

import (
	"context"
	"errors"
	"fmt"
	"strings"
	"sync"
	"time"

	"github.com/SpellingDragon/tagent/runtime/task/approval"
	"trpc.group/trpc-go/trpc-agent-go/log"
)

// ErrApprovalNotApprover reports a message-channel ruling from a user outside
// the approver whitelist: an empty whitelist refuses every message ruling.
var ErrApprovalNotApprover = errors.New("wechat-bot: the sender is not in the approval whitelist")

// ErrApprovalAmbiguous reports a ruling whose digest prefix names more than one
// pending request: an ambiguous ruling is refused instead of applied to a guess.
var ErrApprovalAmbiguous = errors.New("wechat-bot: the reply names more than one pending approval")

// ErrApprovalDisabled reports a ruling attempted when the host mounts no approval plugin.
var ErrApprovalDisabled = errors.New("wechat-bot: approval plugin is not mounted on this host")

// minApprovalPrefix is the shortest digest prefix a ruling may name.
const minApprovalPrefix = 4

// approvalSender is the narrow outbound face the gateway announces requests
// over; *wechat.Bot satisfies it.
type approvalSender interface {
	SendTextToUser(ctx context.Context, toUserID, text string) error
}

// approvalGateway is the host-side approval face: it delivers one request to
// every configured approver chat and resolves a reply against the host's single
// bound ApprovalManager, so a ruling is bound to the arguments that were held.
type approvalGateway struct {
	approvers []string

	mu       sync.RWMutex
	manager  *approval.ApprovalManager
	sender   approvalSender
	notified map[string]bool
	inflight map[string]bool
}

// newApprovalGateway returns the gateway carrying the configured approver whitelist.
// The approval book itself is owned by assembly.Host and attached via BindManager.
func newApprovalGateway(approvers []string) *approvalGateway {
	g := &approvalGateway{}
	for _, id := range approvers {
		if id = strings.TrimSpace(id); id != "" {
			g.approvers = append(g.approvers, id)
		}
	}
	return g
}

// BindManager attaches the host's single approval manager (host.Approvals()).
func (g *approvalGateway) BindManager(manager *approval.ApprovalManager) {
	if g == nil {
		return
	}
	g.mu.Lock()
	g.manager = manager
	g.mu.Unlock()
}

// Manager reports the bound host approval manager, or nil when approval is not mounted.
func (g *approvalGateway) Manager() *approval.ApprovalManager {
	if g == nil {
		return nil
	}
	g.mu.RLock()
	defer g.mu.RUnlock()
	return g.manager
}

// Enabled reports whether the host mounted the approval plugin and bound its manager.
func (g *approvalGateway) Enabled() bool { return g != nil && g.Manager() != nil }

// SetSender binds the outbound channel the requests are announced over.
func (g *approvalGateway) SetSender(sender approvalSender) {
	g.mu.Lock()
	g.sender = sender
	g.mu.Unlock()
}

// IsApprover reports whether one user may rule over a request through the
// message channel.
func (g *approvalGateway) IsApprover(userID string) bool {
	userID = strings.TrimSpace(userID)
	if userID == "" {
		return false
	}
	for _, id := range g.approvers {
		if id == userID {
			return true
		}
	}
	return false
}

// Deliver offers one approval request to every configured approver chat. No
// approver and no sender are named failures: the caller surfaces visible
// delivery gaps instead of silently dropping the request.
func (g *approvalGateway) Deliver(ctx context.Context, req approval.ApprovalRequest) error {
	g.mu.RLock()
	sender := g.sender
	g.mu.RUnlock()
	if len(g.approvers) == 0 {
		return errors.New("wechat-bot: no approval recipient is configured (app.wechat.approvers)")
	}
	if sender == nil {
		return errors.New("wechat-bot: the wechat sender is not ready")
	}
	digest := shortDigest(req.ArgsDigest)
	text := fmt.Sprintf("⚠ 审批请求（tool=%s）\ndigest: %s\n批准回复: approve %s ｜ 拒绝: reject %s",
		req.ToolName, digest, digest, digest)
	var failures []error
	for _, to := range g.approvers {
		if err := sender.SendTextToUser(ctx, to, text); err != nil {
			failures = append(failures, fmt.Errorf("%s: %w", to, err))
		}
	}
	return errors.Join(failures...)
}

// NotifyPending announces every pending approval request that has not yet been
// delivered to the configured approver chats. Failed deliveries stay unmarked so
// a later pass retries once the sender is ready, and settled IDs are pruned.
func (g *approvalGateway) NotifyPending(ctx context.Context) error {
	if g == nil {
		return nil
	}
	manager := g.Manager()
	if manager == nil {
		return nil
	}
	pending := manager.Pending()
	active := make(map[string]struct{}, len(pending))
	for _, req := range pending {
		active[req.ID] = struct{}{}
	}
	g.mu.Lock()
	if g.notified == nil {
		g.notified = make(map[string]bool)
	}
	if g.inflight == nil {
		g.inflight = make(map[string]bool)
	}
	for id := range g.notified {
		if _, ok := active[id]; !ok {
			delete(g.notified, id)
		}
	}
	var toSend []approval.ApprovalRequest
	for _, req := range pending {
		if g.notified[req.ID] || g.inflight[req.ID] {
			continue
		}
		g.inflight[req.ID] = true
		toSend = append(toSend, *req)
	}
	g.mu.Unlock()

	var failures []error
	for _, req := range toSend {
		err := g.Deliver(ctx, req)
		g.mu.Lock()
		delete(g.inflight, req.ID)
		if err == nil {
			g.notified[req.ID] = true
		}
		g.mu.Unlock()
		if err != nil {
			log.Warnf("[approval] pending request %s was not delivered: %v", req.ID, err)
			failures = append(failures, fmt.Errorf("%s: %w", req.ID, err))
		}
	}
	return errors.Join(failures...)
}

// approvalNotifyInterval is the polling cadence for pushing newly persisted pending requests.
const approvalNotifyInterval = 50 * time.Millisecond

// StartNotifier polls for newly persisted pending approvals until ctx is cancelled.
func (g *approvalGateway) StartNotifier(ctx context.Context) {
	if g == nil || ctx == nil {
		return
	}
	_ = g.NotifyPending(ctx)
	ticker := time.NewTicker(approvalNotifyInterval)
	defer ticker.Stop()
	for {
		select {
		case <-ctx.Done():
			return
		case <-ticker.C:
			_ = g.NotifyPending(ctx)
		}
	}
}

// Resolve reads one ruling reply. It reports handled=false for a message that is
// not a ruling, so the message continues as a chat turn. A disabled approval
// plugin, a ruling from outside the whitelist, an ambiguous prefix and an
// unknown prefix are named refusals; the bound host manager decides the matched
// request under the digest it holds.
func (g *approvalGateway) Resolve(from, text string) (handled bool, reply string, err error) {
	status, prefix, ok := parseApprovalReply(text)
	if !ok {
		return false, "", nil
	}
	manager := g.Manager()
	if manager == nil {
		return true, "审批模块未启用（请在 plugins 中挂载 approval）。", ErrApprovalDisabled
	}
	by := strings.TrimSpace(from)
	if !g.IsApprover(by) {
		return true, "你没有审批权限（不在 app.wechat.approvers 白名单）。请由白名单内的审批人在微信中回复批准或拒绝。", ErrApprovalNotApprover
	}
	req, err := g.match(manager, prefix)
	if err != nil {
		log.Warnf("[approval] ruling from %s refused: %v", by, err)
		return true, "审批失败: " + err.Error(), err
	}
	decided, err := manager.Decide(req.ID, status, "wechat:"+by)
	if err != nil {
		log.Warnf("[approval] decide %s refused: %v", req.ID, err)
		return true, "审批失败: " + err.Error(), err
	}
	log.Infof("[approval] request %s decided %s by %s (tool=%s)", decided.ID, decided.Status, by, decided.ToolName)
	note := ""
	if decided.Status == approval.ApprovalApproved {
		if decided.ToolName == "tagent:tool-call-batch" {
			note = "；等待中的调用批次将继续执行"
		} else {
			note = "；请重发或继续该请求以单次核销执行"
		}
	}
	return true, fmt.Sprintf("审批已记录：%s %s（tool=%s, digest=%s）%s",
		decided.ID, decided.Status, decided.ToolName, shortDigest(decided.ArgsDigest), note), nil
}

// match reports the one pending request whose digest starts with the prefix. An
// unknown prefix and an ambiguous prefix are refused by name.
func (g *approvalGateway) match(manager *approval.ApprovalManager, prefix string) (*approval.ApprovalRequest, error) {
	prefix = strings.ToLower(strings.TrimSpace(prefix))
	if len(prefix) < minApprovalPrefix {
		return nil, fmt.Errorf("%w: 前缀至少 %d 位十六进制字符", approval.ErrApprovalNotFound, minApprovalPrefix)
	}
	var found []*approval.ApprovalRequest
	for _, req := range manager.Pending() {
		if strings.HasPrefix(strings.ToLower(req.ArgsDigest), prefix) {
			found = append(found, req)
		}
	}
	switch len(found) {
	case 0:
		return nil, fmt.Errorf("%w: 前缀 %s", approval.ErrApprovalNotFound, prefix)
	case 1:
		return found[0], nil
	default:
		return nil, fmt.Errorf("%w: 前缀 %s 命中 %d 条", ErrApprovalAmbiguous, prefix, len(found))
	}
}

// parseApprovalReply reads one ruling reply: the verb beside the digest prefix
// an approver answers with. A message that carries neither is not a ruling.
func parseApprovalReply(text string) (approval.ApprovalStatus, string, bool) {
	fields := strings.Fields(text)
	if len(fields) < 2 {
		return "", "", false
	}
	verb, prefix := strings.ToLower(fields[0]), strings.TrimSpace(fields[1])
	switch verb {
	case "approve", "批准":
		return approval.ApprovalApproved, prefix, true
	case "reject", "拒绝":
		return approval.ApprovalDenied, prefix, true
	default:
		return "", "", false
	}
}

// shortDigest renders the readable prefix of one argument digest.
func shortDigest(digest string) string {
	if len(digest) > 8 {
		return digest[:8]
	}
	return digest
}
