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
	"unicode/utf8"

	"github.com/SpellingDragon/tagent/runtime/task/approval"
	"trpc.group/trpc-go/trpc-agent-go/log"
)

// ErrApprovalNotApprover reports a message-channel ruling from a user outside
// the approver whitelist: an empty whitelist refuses every message ruling.
var ErrApprovalNotApprover = errors.New("wechat-bot: the sender is not in the approval whitelist")

// ErrApprovalAmbiguous reports a ruling that matches more than one pending
// request: an ambiguous ruling is refused instead of applied to a guess.
var ErrApprovalAmbiguous = errors.New("wechat-bot: the reply names more than one pending approval")

// ErrApprovalDisabled reports a ruling attempted when the host mounts no approval plugin.
var ErrApprovalDisabled = errors.New("wechat-bot: approval plugin is not mounted on this host")

const (
	// minApprovalPrefix is the shortest request identity prefix a ruling may name.
	minApprovalPrefix = 4
	// approvalPreviewMaxRunes bounds the rune length of the rendered argument summary.
	approvalPreviewMaxRunes = 160
	// approvalRetryBaseDelay is the initial per-approver retry backoff after a send failure.
	approvalRetryBaseDelay = 100 * time.Millisecond
	// approvalRetryMaxDelay caps exponential backoff for failed approver notifications.
	approvalRetryMaxDelay = 30 * time.Second
	// approvalIdleCheckDelay is the low-frequency fallback check interval while idle.
	approvalIdleCheckDelay = 2 * time.Second
	// approvalDrivePollDelay is the check interval while a host drive is actively running.
	approvalDrivePollDelay = 100 * time.Millisecond
)

// approvalIDPrefixes lists standard request identity prefixes stripped during
// unambiguous short-code matching.
var approvalIDPrefixes = []string{"approval-batch-", "approval-", "appr-", "hold-"}

// approvalSender is the narrow outbound face the gateway announces requests
// over; *wechat.Bot satisfies it.
type approvalSender interface {
	SendTextToUser(ctx context.Context, toUserID, text string) error
}

// approverBackoff tracks retry attempts and the next eligible delivery time for
// one (request ID, approver) pair.
type approverBackoff struct {
	attempts  int
	nextRetry time.Time
}

// approvalGateway is the host-side approval face: it delivers each pending
// request idempotently per (request ID, approver) with exponential backoff and
// resolves replies by unique request identity against the host's single bound
// ApprovalManager.
type approvalGateway struct {
	approvers []string

	mu              sync.Mutex
	manager         *approval.ApprovalManager
	sender          approvalSender
	delivered       map[string]map[string]bool
	retries         map[string]map[string]approverBackoff
	inflight        map[string]map[string]bool
	wakeCh          chan struct{}
	notifierRunning bool
	activeDrives    int
	now             func() time.Time
	retryBase       time.Duration
	retryMax        time.Duration
}

// newApprovalGateway returns the gateway carrying the configured approver whitelist.
// The approval book itself is owned by assembly.Host and attached via BindManager.
func newApprovalGateway(approvers []string) *approvalGateway {
	g := &approvalGateway{
		wakeCh:    make(chan struct{}, 1),
		now:       time.Now,
		retryBase: approvalRetryBaseDelay,
		retryMax:  approvalRetryMaxDelay,
	}
	seen := make(map[string]bool, len(approvers))
	for _, id := range approvers {
		if id = strings.TrimSpace(id); id != "" && !seen[id] {
			seen[id] = true
			g.approvers = append(g.approvers, id)
		}
	}
	return g
}

func (g *approvalGateway) clockNow() time.Time {
	g.mu.Lock()
	fn := g.now
	g.mu.Unlock()
	if fn != nil {
		return fn()
	}
	return time.Now()
}

func (g *approvalGateway) baseRetryDelayLocked() time.Duration {
	if g.retryBase > 0 {
		return g.retryBase
	}
	return approvalRetryBaseDelay
}

func (g *approvalGateway) maxRetryDelayLocked() time.Duration {
	if g.retryMax > 0 {
		return g.retryMax
	}
	return approvalRetryMaxDelay
}

func (g *approvalGateway) computeBackoffLocked(attempts int) time.Duration {
	base := g.baseRetryDelayLocked()
	maxDelay := g.maxRetryDelayLocked()
	if base >= maxDelay || attempts <= 1 {
		if base > maxDelay {
			return maxDelay
		}
		return base
	}
	delay := base
	for i := 1; i < attempts && delay < maxDelay; i++ {
		if delay > maxDelay/2 {
			delay = maxDelay
			break
		}
		delay *= 2
	}
	if delay > maxDelay {
		return maxDelay
	}
	return delay
}

func (g *approvalGateway) ensureWakeChLocked() chan struct{} {
	if g.wakeCh == nil {
		g.wakeCh = make(chan struct{}, 1)
	}
	return g.wakeCh
}

// Trigger wakes the active notifier loop without blocking so newly parked
// approvals or state changes are processed immediately.
func (g *approvalGateway) Trigger() {
	if g == nil {
		return
	}
	g.mu.Lock()
	ch := g.ensureWakeChLocked()
	g.mu.Unlock()
	select {
	case ch <- struct{}{}:
	default:
	}
}

// TrackDrive marks an active host drive so the single notifier checks for
// mid-turn parked approvals and returns an idempotent release function.
func (g *approvalGateway) TrackDrive() func() {
	if g == nil {
		return func() {}
	}
	g.mu.Lock()
	g.activeDrives++
	g.mu.Unlock()
	g.Trigger()
	var once sync.Once
	return func() {
		once.Do(func() {
			g.mu.Lock()
			if g.activeDrives > 0 {
				g.activeDrives--
			}
			g.mu.Unlock()
			g.Trigger()
		})
	}
}

// BindManager attaches the host's single approval manager (host.Approvals()).
func (g *approvalGateway) BindManager(manager *approval.ApprovalManager) {
	if g == nil {
		return
	}
	g.mu.Lock()
	g.manager = manager
	g.mu.Unlock()
	g.Trigger()
}

// Manager reports the bound host approval manager, or nil when approval is not mounted.
func (g *approvalGateway) Manager() *approval.ApprovalManager {
	if g == nil {
		return nil
	}
	g.mu.Lock()
	defer g.mu.Unlock()
	return g.manager
}

// Enabled reports whether the host mounted the approval plugin and bound its manager.
func (g *approvalGateway) Enabled() bool { return g != nil && g.Manager() != nil }

// SetSender binds the outbound channel the requests are announced over.
func (g *approvalGateway) SetSender(sender approvalSender) {
	if g == nil {
		return
	}
	g.mu.Lock()
	g.sender = sender
	g.mu.Unlock()
	g.Trigger()
}

// IsApprover reports whether one user may rule over a request through the
// message channel.
func (g *approvalGateway) IsApprover(userID string) bool {
	if g == nil {
		return false
	}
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

func (g *approvalGateway) markDeliveredLocked(reqID, approver string) {
	if g.delivered == nil {
		g.delivered = make(map[string]map[string]bool)
	}
	if g.delivered[reqID] == nil {
		g.delivered[reqID] = make(map[string]bool)
	}
	g.delivered[reqID][approver] = true
	if perReq := g.retries[reqID]; perReq != nil {
		delete(perReq, approver)
		if len(perReq) == 0 {
			delete(g.retries, reqID)
		}
	}
}

func (g *approvalGateway) recordFailureLocked(reqID, approver string, now time.Time) (int, time.Duration) {
	if g.retries == nil {
		g.retries = make(map[string]map[string]approverBackoff)
	}
	if g.retries[reqID] == nil {
		g.retries[reqID] = make(map[string]approverBackoff)
	}
	attempts := g.retries[reqID][approver].attempts + 1
	delay := g.computeBackoffLocked(attempts)
	g.retries[reqID][approver] = approverBackoff{
		attempts:  attempts,
		nextRetry: now.Add(delay),
	}
	return attempts, delay
}

func (g *approvalGateway) clearRequestState(reqID string) {
	if g == nil || reqID == "" {
		return
	}
	g.mu.Lock()
	delete(g.delivered, reqID)
	delete(g.retries, reqID)
	delete(g.inflight, reqID)
	g.mu.Unlock()
}

func (g *approvalGateway) pruneSettledLocked(active map[string]struct{}) {
	for id := range g.delivered {
		if _, ok := active[id]; !ok {
			delete(g.delivered, id)
		}
	}
	for id := range g.retries {
		if _, ok := active[id]; !ok {
			delete(g.retries, id)
		}
	}
	for id := range g.inflight {
		if _, ok := active[id]; !ok {
			delete(g.inflight, id)
		}
	}
}

// Deliver offers one approval request to every configured approver chat that has
// not yet received it. Missing approvers or sender are reported by name.
func (g *approvalGateway) Deliver(ctx context.Context, req approval.ApprovalRequest) error {
	if g == nil {
		return nil
	}
	g.mu.Lock()
	sender := g.sender
	g.mu.Unlock()
	if len(g.approvers) == 0 {
		return errors.New("wechat-bot: no approval recipient is configured (app.wechat.approvers)")
	}
	if sender == nil {
		return errors.New("wechat-bot: the wechat sender is not ready")
	}
	text := formatApprovalMessage(req)
	var failures []error
	for _, to := range g.approvers {
		g.mu.Lock()
		if g.delivered[req.ID][to] || g.inflight[req.ID][to] {
			g.mu.Unlock()
			continue
		}
		if g.inflight == nil {
			g.inflight = make(map[string]map[string]bool)
		}
		if g.inflight[req.ID] == nil {
			g.inflight[req.ID] = make(map[string]bool)
		}
		g.inflight[req.ID][to] = true
		g.mu.Unlock()

		err := sender.SendTextToUser(ctx, to, text)
		sentAt := g.clockNow()

		g.mu.Lock()
		if perReq := g.inflight[req.ID]; perReq != nil {
			delete(perReq, to)
			if len(perReq) == 0 {
				delete(g.inflight, req.ID)
			}
		}
		if err == nil {
			g.markDeliveredLocked(req.ID, to)
		} else {
			g.recordFailureLocked(req.ID, to, sentAt)
			failures = append(failures, fmt.Errorf("%s: %w", to, err))
		}
		g.mu.Unlock()
	}
	return errors.Join(failures...)
}

type approvalDeliveryTask struct {
	req  approval.ApprovalRequest
	to   string
	text string
}

// NotifyPending announces pending approval requests per (request ID, approver)
// while respecting per-pair idempotency and exponential retry backoff, and
// prunes tracking state once a request leaves Pending.
func (g *approvalGateway) NotifyPending(ctx context.Context) error {
	return g.notifyPending(ctx, true)
}

func (g *approvalGateway) notifyPending(ctx context.Context, triggerOnFailure bool) error {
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
	now := g.clockNow()

	g.mu.Lock()
	g.pruneSettledLocked(active)
	if len(pending) == 0 {
		g.mu.Unlock()
		return nil
	}
	sender := g.sender
	if len(g.approvers) == 0 {
		g.mu.Unlock()
		return errors.New("wechat-bot: no approval recipient is configured (app.wechat.approvers)")
	}
	if sender == nil {
		g.mu.Unlock()
		return errors.New("wechat-bot: the wechat sender is not ready")
	}
	if g.inflight == nil {
		g.inflight = make(map[string]map[string]bool)
	}
	var tasks []approvalDeliveryTask
	for _, req := range pending {
		var text string
		for _, to := range g.approvers {
			if g.delivered[req.ID][to] || g.inflight[req.ID][to] {
				continue
			}
			if st, hasRetry := g.retries[req.ID][to]; hasRetry && now.Before(st.nextRetry) {
				continue
			}
			if g.inflight[req.ID] == nil {
				g.inflight[req.ID] = make(map[string]bool)
			}
			g.inflight[req.ID][to] = true
			if text == "" {
				text = formatApprovalMessage(*req)
			}
			tasks = append(tasks, approvalDeliveryTask{req: *req, to: to, text: text})
		}
	}
	g.mu.Unlock()

	var failures []error
	for _, task := range tasks {
		err := sender.SendTextToUser(ctx, task.to, task.text)
		sentAt := g.clockNow()
		g.mu.Lock()
		if perReq := g.inflight[task.req.ID]; perReq != nil {
			delete(perReq, task.to)
			if len(perReq) == 0 {
				delete(g.inflight, task.req.ID)
			}
		}
		if err == nil {
			g.markDeliveredLocked(task.req.ID, task.to)
			g.mu.Unlock()
			continue
		}
		attempts, delay := g.recordFailureLocked(task.req.ID, task.to, sentAt)
		g.mu.Unlock()
		log.Warnf("[approval] pending request %s to %s was not delivered (attempt=%d, retry_in=%s): %v",
			task.req.ID, task.to, attempts, delay, err)
		failures = append(failures, fmt.Errorf("%s(%s): %w", task.req.ID, task.to, err))
	}
	if len(failures) > 0 && triggerOnFailure {
		g.Trigger()
	}
	return errors.Join(failures...)
}

func (g *approvalGateway) nextWaitDuration() time.Duration {
	now := g.clockNow()
	g.mu.Lock()
	defer g.mu.Unlock()

	wait := approvalIdleCheckDelay
	if g.activeDrives > 0 && approvalDrivePollDelay < wait {
		wait = approvalDrivePollDelay
	}
	for _, perApprover := range g.retries {
		for _, st := range perApprover {
			d := st.nextRetry.Sub(now)
			if d <= 0 {
				return time.Millisecond
			}
			if d < wait {
				wait = d
			}
		}
	}
	return wait
}

// StartNotifier runs the single event-driven notifier loop until ctx ends.
// Concurrent invocations return immediately when one notifier is already active.
func (g *approvalGateway) StartNotifier(ctx context.Context) {
	if g == nil || ctx == nil {
		return
	}
	g.mu.Lock()
	if g.notifierRunning {
		g.mu.Unlock()
		return
	}
	g.notifierRunning = true
	wakeCh := g.ensureWakeChLocked()
	g.mu.Unlock()
	defer func() {
		g.mu.Lock()
		g.notifierRunning = false
		g.mu.Unlock()
	}()

	_ = g.notifyPending(ctx, false)
	timer := time.NewTimer(g.nextWaitDuration())
	defer func() {
		if !timer.Stop() {
			select {
			case <-timer.C:
			default:
			}
		}
	}()

	resetTimer := func(d time.Duration) {
		if !timer.Stop() {
			select {
			case <-timer.C:
			default:
			}
		}
		timer.Reset(d)
	}

	for {
		select {
		case <-ctx.Done():
			return
		case <-wakeCh:
			_ = g.notifyPending(ctx, false)
			resetTimer(g.nextWaitDuration())
		case <-timer.C:
			_ = g.notifyPending(ctx, false)
			resetTimer(g.nextWaitDuration())
		}
	}
}

// Resolve reads one ruling reply. It reports handled=false for a message that is
// not a ruling, so the message continues as a chat turn. A disabled approval
// plugin, a ruling from outside the whitelist, an ambiguous target and an
// unknown request identity are named refusals; the bound host manager decides
// the matched request by its unique ID.
func (g *approvalGateway) Resolve(from, text string) (handled bool, reply string, err error) {
	status, token, ok := parseApprovalReply(text)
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
	req, err := g.match(manager, token)
	if err != nil {
		log.Warnf("[approval] ruling from %s refused: %v", by, err)
		return true, "审批失败: " + err.Error(), err
	}
	decided, err := manager.Decide(req.ID, status, "wechat:"+by)
	if err != nil {
		log.Warnf("[approval] decide %s refused: %v", req.ID, err)
		return true, "审批失败: " + err.Error(), err
	}
	g.clearRequestState(decided.ID)
	g.Trigger()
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

// match resolves one pending approval request by unique request ID, unambiguous
// short prefix, or omitted token when exactly one pending request exists.
func (g *approvalGateway) match(manager *approval.ApprovalManager, token string) (*approval.ApprovalRequest, error) {
	pending := manager.Pending()
	token = strings.TrimSpace(token)
	if token == "" {
		switch len(pending) {
		case 0:
			return nil, fmt.Errorf("%w: 当前无待审批请求", approval.ErrApprovalNotFound)
		case 1:
			return pending[0], nil
		default:
			return nil, fmt.Errorf("%w: 当前有 %d 条待审批请求，请携带单号回复", ErrApprovalAmbiguous, len(pending))
		}
	}

	var foldExact []*approval.ApprovalRequest
	for _, req := range pending {
		if req.ID == token {
			return req, nil
		}
		if strings.EqualFold(req.ID, token) {
			foldExact = append(foldExact, req)
		}
	}
	if len(foldExact) == 1 {
		return foldExact[0], nil
	}
	if len(foldExact) > 1 {
		return nil, fmt.Errorf("%w: 单号 %s 命中 %d 条", ErrApprovalAmbiguous, token, len(foldExact))
	}

	if len(token) < minApprovalPrefix {
		return nil, fmt.Errorf("%w: 单号前缀至少 %d 位字符", approval.ErrApprovalNotFound, minApprovalPrefix)
	}
	lowerToken := strings.ToLower(token)
	var found []*approval.ApprovalRequest
	for _, req := range pending {
		if strings.HasPrefix(strings.ToLower(req.ID), lowerToken) {
			found = append(found, req)
		}
	}
	if len(found) == 0 {
		for _, req := range pending {
			if suffix := stripApprovalIDPrefix(strings.ToLower(req.ID)); suffix != "" && strings.HasPrefix(suffix, lowerToken) {
				found = append(found, req)
			}
		}
	}
	switch len(found) {
	case 0:
		return nil, fmt.Errorf("%w: 单号 %s", approval.ErrApprovalNotFound, token)
	case 1:
		return found[0], nil
	default:
		return nil, fmt.Errorf("%w: 单号前缀 %s 命中 %d 条", ErrApprovalAmbiguous, token, len(found))
	}
}

// parseApprovalReply parses an approval verb and optional target request token
// (ignoring trailing note words). Unrecognized messages return ok=false.
func parseApprovalReply(text string) (approval.ApprovalStatus, string, bool) {
	fields := strings.Fields(text)
	if len(fields) == 0 {
		return "", "", false
	}
	verb := strings.ToLower(fields[0])
	token := ""
	if len(fields) >= 2 {
		token = strings.TrimSpace(fields[1])
	}
	switch verb {
	case "approve", "批准", "同意":
		return approval.ApprovalApproved, token, true
	case "reject", "deny", "拒绝":
		return approval.ApprovalDenied, token, true
	default:
		return "", "", false
	}
}

// formatApprovalMessage renders one approval notification carrying the unique
// request ID, risk metadata and UTF-8 rune-safe argument preview.
func formatApprovalMessage(req approval.ApprovalRequest) string {
	var b strings.Builder
	fmt.Fprintf(&b, "⚠ 审批请求（tool=%s）\n", req.ToolName)
	shortID := shortApprovalID(req.ID)
	if shortID != "" && shortID != req.ID {
		fmt.Fprintf(&b, "单号: %s（短码: %s）\n", req.ID, shortID)
	} else {
		fmt.Fprintf(&b, "单号: %s\n", req.ID)
	}
	var riskParts []string
	if level := strings.TrimSpace(req.RiskLevel); level != "" {
		riskParts = append(riskParts, "风险: "+level)
	}
	if rule := strings.TrimSpace(req.RuleID); rule != "" {
		riskParts = append(riskParts, "规则: "+rule)
	}
	if len(riskParts) > 0 {
		fmt.Fprintf(&b, "%s\n", strings.Join(riskParts, " ｜ "))
	}
	if reason := sanitizeApprovalPreview(req.Reason, approvalPreviewMaxRunes); reason != "" {
		fmt.Fprintf(&b, "原因: %s\n", reason)
	}
	if preview := sanitizeApprovalPreview(req.ArgsPreview, approvalPreviewMaxRunes); preview != "" {
		fmt.Fprintf(&b, "参数: %s\n", preview)
	}
	fmt.Fprintf(&b, "批准回复: approve %s ｜ 拒绝: reject %s\n（仅 1 条待批时可直接回复 approve/批准 或 reject/拒绝）", req.ID, req.ID)
	return b.String()
}

func stripApprovalIDPrefix(lowerID string) string {
	for _, prefix := range approvalIDPrefixes {
		if strings.HasPrefix(lowerID, prefix) {
			return strings.TrimPrefix(lowerID, prefix)
		}
	}
	return ""
}

func shortApprovalID(id string) string {
	lower := strings.ToLower(id)
	for _, prefix := range approvalIDPrefixes {
		if strings.HasPrefix(lower, prefix) {
			rest := id[len(prefix):]
			restRunes := []rune(rest)
			if len(restRunes) > 8 {
				return id[:len(prefix)] + string(restRunes[:8])
			}
			return id
		}
	}
	runes := []rune(id)
	if len(runes) > 16 {
		return string(runes[:16])
	}
	return id
}

// sanitizeApprovalPreview strips invalid UTF-8 bytes, flattens whitespace and
// truncates on rune boundaries so multi-byte characters are never split.
func sanitizeApprovalPreview(raw string, maxRunes int) string {
	if raw == "" {
		return ""
	}
	runes := make([]rune, 0, len(raw))
	for i := 0; i < len(raw); {
		r, size := utf8.DecodeRuneInString(raw[i:])
		i += size
		if r == utf8.RuneError && size == 1 {
			continue
		}
		if r == '\r' || r == '\n' || r == '\t' {
			r = ' '
		}
		runes = append(runes, r)
	}
	cleaned := strings.TrimSpace(string(runes))
	if cleaned == "" {
		return ""
	}
	outRunes := []rune(cleaned)
	if maxRunes > 0 && len(outRunes) > maxRunes {
		return string(outRunes[:maxRunes]) + "…"
	}
	return cleaned
}

// shortDigest renders the readable prefix of one argument digest.
func shortDigest(digest string) string {
	if len(digest) > 8 {
		return digest[:8]
	}
	return digest
}
