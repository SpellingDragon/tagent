// wechat_notice.go 是两条一次性启动通知：保险链换装的重启恢复通报与上一世重启失败的系统告警。
// 两者直接以启动标记文件为事实载体构造幂等唤醒，经宿主唯一驱动面进入运维会话，仅在成功受理后
// 重命名消费标记。
package main

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"errors"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"sort"
	"strconv"
	"strings"
	"time"

	"github.com/SpellingDragon/tagent/api/durable"
	"github.com/SpellingDragon/tagent/api/event"
	tagentmodel "github.com/SpellingDragon/tagent/api/model"
	"github.com/SpellingDragon/tagent/assembly"
	"github.com/SpellingDragon/tagent/memory"
	"github.com/SpellingDragon/tagent/memory/ledger"
	"github.com/SpellingDragon/tagent/runtime/task"
	"trpc.group/trpc-go/trpc-agent-go/log"
)

const (
	// restartDoneFreshWindow 是新鲜度窗：标记文件新于此窗内的启动才算重启恢复，否则按冷启动处理。
	restartDoneFreshWindow = 10 * time.Minute

	// walTailEventLimit 与 walTailSummaryMaxChars 是通报的令牌预算：尾现场块只取最新的有限条、
	// 每条摘要截断，绝不带事件全文——通报要进上下文，不是日志。
	walTailEventLimit      = 12
	walTailSummaryMaxChars = 160

	// noticeConsumedSuffix 是消费标记的重命名后缀。
	noticeConsumedSuffix = ".notified"

	// systemAlertConsumedSuffix 是系统告警消费标记的重命名后缀。
	systemAlertConsumedSuffix = ".consumed"
)

// noticeWaker drives one startup notice directly through the host's invoke path
// under a deterministic invocation identity.
type noticeWaker interface {
	WakeNotice(ctx context.Context, addr event.Address, invocationID event.InvocationID, source string, msg tagentmodel.Message) error
}

// noticeOps names the fixed target of the two startup notices: the ops session
// address and the single host wake path that drives it.
type noticeOps struct {
	address event.Address
	wake    noticeWaker
}

// stableNoticeInvocationID derives a deterministic invocation identity from the
// target session, source, marker path, modification timestamp and raw marker content.
func stableNoticeInvocationID(addr event.Address, source, markerPath string, modTime time.Time, raw []byte) event.InvocationID {
	h := sha256.New()
	_, _ = io.WriteString(h, string(addr.AgentID))
	_, _ = h.Write([]byte{0})
	_, _ = io.WriteString(h, string(addr.SessionID))
	_, _ = h.Write([]byte{0})
	_, _ = io.WriteString(h, source)
	_, _ = h.Write([]byte{0})
	if markerPath != "" {
		_, _ = io.WriteString(h, filepath.Clean(markerPath))
	}
	_, _ = h.Write([]byte{0})
	if !modTime.IsZero() {
		_, _ = io.WriteString(h, strconv.FormatInt(modTime.UTC().UnixNano(), 10))
	}
	_, _ = h.Write([]byte{0})
	_, _ = h.Write(raw)
	digest := hex.EncodeToString(h.Sum(nil))[:16]
	return event.InvocationID(string(addr.SessionID) + "#notice:" + source + ":" + digest)
}

// retireNoticeMarker renames markerPath to markerPath+suffix after a successful
// host invocation; missing files are ignored and rename failures are logged.
func retireNoticeMarker(markerPath, suffix, tag string) {
	if markerPath == "" || suffix == "" {
		return
	}
	consumed := markerPath + suffix
	if err := os.Rename(markerPath, consumed); err != nil {
		if !os.IsNotExist(err) {
			log.Warnf("[%s] rename consumed marker %s failed: %v", tag, markerPath, err)
		}
		return
	}
	log.Infof("[%s] marker consumed -> %s", tag, consumed)
}

// detectRestartMarker 判定本次启动是否为重启恢复：只看换装标记是否存在且足够新鲜。标记由保险链在
// 派生新进程之前写好，故无竞态；冷启动从不产生标记，故不会假阳性。
func detectRestartMarker(noticePath string, now time.Time) bool {
	st, err := os.Stat(noticePath)
	if err != nil {
		return false
	}
	return now.Sub(st.ModTime()) <= restartDoneFreshWindow
}

// parseNoticeMetadata 解析标记原文的键值档案；空结果返回 nil，由通报正文显式标注降级。
func parseNoticeMetadata(raw []byte) map[string]string {
	meta := make(map[string]string)
	for _, line := range strings.Split(string(raw), "\n") {
		line = strings.TrimSpace(line)
		if i := strings.Index(line, ":"); i > 0 {
			k := strings.TrimSpace(line[:i])
			v := strings.TrimSpace(line[i+1:])
			if k != "" {
				meta[k] = v
			}
		}
	}
	if len(meta) == 0 {
		return nil
	}
	return meta
}

// readNoticeMetadata 解析标记文件的键值档案；缺失或读不到返回 nil，由通报正文显式标注降级。
func readNoticeMetadata(path string) map[string]string {
	raw, err := os.ReadFile(path)
	if err != nil {
		return nil
	}
	return parseNoticeMetadata(raw)
}

// tailQuerier 只声明取尾事件真正用到的能力：完整存储与测试替身都无需实现一堆无关方法即可满足。
type tailQuerier interface {
	QueryEvents(ctx context.Context, opts memory.QueryOptions) ([]memory.EventReference, error)
}

// agentTailQuerier 按精确 agent 身份读取最新尾事件。
type agentTailQuerier interface {
	QueryAgentTail(ctx context.Context, agentName string, limit int) ([]memory.EventReference, error)
}

// errSceneUnwired 是“本进程的 run 不观察任何持久存储层”的具名降级因：通报必须说出原因，
// 而不是印一个空现场块。
var errSceneUnwired = errors.New("wechat-bot: the assembled run observes no storage tier")

// sceneFace 是现场块的读面：一次观察读（本进程 run 能看到的事实链尾部）。读面缺席时
// 按名拒绝，故通报走具名降级而非空块。
type sceneFace struct {
	read      func(ctx context.Context, opts memory.QueryOptions) ([]memory.EventReference, error)
	readAgent func(ctx context.Context, agentName string, limit int) ([]memory.EventReference, error)
}

func (s sceneFace) QueryEvents(ctx context.Context, opts memory.QueryOptions) ([]memory.EventReference, error) {
	if s.read != nil {
		return s.read(ctx, opts)
	}
	if s.readAgent != nil {
		return s.readAgent(ctx, "", opts.Limit)
	}
	return nil, errSceneUnwired
}

func (s sceneFace) QueryAgentTail(ctx context.Context, agentName string, limit int) ([]memory.EventReference, error) {
	if s.readAgent != nil {
		return s.readAgent(ctx, agentName, limit)
	}
	if s.read != nil {
		return s.read(ctx, memory.QueryOptions{
			Limit:   limit,
			OrderBy: memory.QueryOrderByDesc,
		})
	}
	return nil, errSceneUnwired
}

// opsScene 是两条启动通知在生产装配里读的现场面：经只读 FactStore 视图按 HeadersOnly 有界扫描
// 活跃会话尾部事件头，避免解码完整历史正文。本进程未装配持久存储层时返回按名拒绝的读面。
func opsScene(host *assembly.Host, memoryRoot string) tailQuerier {
	if host == nil {
		return sceneFace{}
	}
	run := host.Run()
	root := strings.TrimSpace(memoryRoot)
	if run == nil || root == "" {
		return sceneFace{}
	}
	return sceneFace{readAgent: func(ctx context.Context, agentName string, limit int) ([]memory.EventReference, error) {
		if err := ctx.Err(); err != nil {
			return nil, err
		}
		store, err := ledger.OpenFactStore(ctx, ledger.StorageConfig{
			Type:        ledger.StorageJournal,
			Root:        root,
			WriteRights: false,
		})
		if err != nil {
			return nil, err
		}
		defer func() { _ = store.Close() }()

		target := event.AgentID(strings.TrimSpace(agentName))
		sessions := run.ActiveSessions(target)
		return scanBoundedHeaderTail(ctx, store, sessions, target, limit)
	}}
}

// scanBoundedHeaderTail scans each session scope with HeadersOnly=true and returns
// at most limit recent event references ordered newest-first.
func scanBoundedHeaderTail(ctx context.Context, store durable.FactReader, sessions []event.Address, target event.AgentID, limit int) ([]memory.EventReference, error) {
	refs := make([]memory.EventReference, 0)
	for _, addr := range sessions {
		if target != "" && addr.AgentID != target {
			continue
		}
		records, err := store.Scan(ctx, durable.ScanQuery{
			Scope:       durable.Session(addr),
			HeadersOnly: true,
		})
		if err != nil {
			return nil, err
		}
		taken := 0
		for i := len(records) - 1; i >= 0; i-- {
			hdr := records[i].Header
			if hdr.Type == task.TaskRecordFactType {
				continue
			}
			summary := hdr.Summary
			if summary == "" && hdr.Meta != nil {
				summary = hdr.Meta[event.MetaKeyEventSummary]
			}
			refs = append(refs, memory.EventReference{
				Key:       hdr.ID,
				Type:      hdr.Type,
				Summary:   summary,
				Timestamp: hdr.Timestamp.UnixMilli(),
			})
			taken++
			if limit > 0 && taken >= limit {
				break
			}
		}
	}
	sort.SliceStable(refs, func(i, j int) bool {
		if refs[i].Timestamp != refs[j].Timestamp {
			return refs[i].Timestamp > refs[j].Timestamp
		}
		return refs[i].Key > refs[j].Key
	})
	if limit > 0 && len(refs) > limit {
		refs = refs[:limit]
	}
	return refs, nil
}

// fetchWALTail 按时间倒序取该 agent 最新的有限条事件；查询错误一律上抛以走显式降级。
func fetchWALTail(ctx context.Context, store tailQuerier, agentName string, limit int) ([]memory.EventReference, error) {
	if store == nil {
		return nil, fmt.Errorf("memstore unavailable")
	}
	if byAgent, ok := store.(agentTailQuerier); ok {
		return byAgent.QueryAgentTail(ctx, agentName, limit)
	}
	return store.QueryEvents(ctx, memory.QueryOptions{
		Limit:   limit,
		OrderBy: memory.QueryOrderByDesc,
	})
}

// hasOpenBreakpoint 判断上一世是否中断于回合中途：事件按新到旧取回，最新一条即最后动作。
func hasOpenBreakpoint(refs []memory.EventReference) bool {
	if len(refs) == 0 {
		return false
	}
	switch refs[0].Type {
	case "thinking_plan", "action_command":
		return true
	default:
		return false
	}
}

// buildNoticeText 组装通报三段：元数据、尾现场块、断点判定。降级阶梯每一级都必须在正文里
// 显式写出，不得用一份看起来完整的通报掩盖数据缺失。
func buildNoticeText(meta map[string]string, refs []memory.EventReference, walErr error) string {
	var b strings.Builder
	fmt.Fprintf(&b, "[转世通报] 检测到保险链自替换换装（D1 命中：REINCARNATION_NOTICE 新鲜；PID 详情见元数据段）\n\n")

	b.WriteString("== 元数据 ==\n")
	if meta == nil {
		b.WriteString("（NOTICE 档案缺失——降级：检测依据 NOTICE 自身 mtime，详情查 logs/restart.log）\n")
	} else {
		keys := make([]string, 0, len(meta))
		for k := range meta {
			keys = append(keys, k)
		}
		sort.Strings(keys)
		for _, k := range keys {
			fmt.Fprintf(&b, "%s: %s\n", k, meta[k])
		}
	}

	b.WriteString("\n== WAL 尾现场块（最近事件，时间倒序）==\n")
	switch {
	case walErr != nil:
		fmt.Fprintf(&b, "（现场块不可用：%v——降级，禁静默）\n", walErr)
	case len(refs) == 0:
		b.WriteString("（事件存储为空或查询无结果——降级，禁静默）\n")
	default:
		for _, r := range refs {
			summary := r.Summary
			if runes := []rune(summary); len(runes) > walTailSummaryMaxChars {
				summary = string(runes[:walTailSummaryMaxChars]) + "…"
			}
			summary = strings.ReplaceAll(summary, "\n", " ")
			fmt.Fprintf(&b, "- [evt_%s|%s] %s (%s)\n",
				r.Key, r.Type, summary, time.UnixMilli(r.Timestamp).Format("15:04:05"))
		}
		if hasOpenBreakpoint(refs) {
			b.WriteString("\n断点判定：最后事件止于回合中途且无收尾 agent_output → 上一世最后一回合**中断于此**；\n续作前先核验该时刻的承诺是否已兑现（对照 WAL 与系统实态），勿凭通报默认成功。\n")
		} else {
			b.WriteString("\n断点判定：最后事件为收尾输出 → 上一世回合已闭环，无未兑现承诺迹象。\n")
		}
	}
	return b.String()
}

// noticeWaitMax 与 noticePollStep 是等待标记出现的预算：轮询而非固定 sleep 一次，
// 防止错过慢写入者。
const (
	noticeWaitMax  = 60 * time.Second
	noticePollStep = 500 * time.Millisecond
)

// waitNoticeAppearance 轮询标记直至出现或预算用尽，返回是否见到（新鲜度由调用方判）。
func waitNoticeAppearance(noticePath string, maxWait, poll time.Duration) bool {
	deadline := time.Now().Add(maxWait)
	for {
		if _, err := os.Stat(noticePath); err == nil {
			return true
		}
		if time.Now().After(deadline) {
			return false
		}
		time.Sleep(poll)
	}
}

// injectRestartNotice 是一次性启动钩子：等待新鲜重启标记、组装通报并构造稳定幂等 InvocationID，
// 直接经 ops.wake.WakeNotice 驱动运维会话；仅在调用成功后将标记重命名为 .notified。
func injectRestartNotice(ops noticeOps, tail tailQuerier, agentName, runDir string, noticeWait time.Duration) {
	if !filepath.IsAbs(runDir) {
		if exe, err := os.Executable(); err == nil {
			runDir = filepath.Join(filepath.Dir(exe), runDir)
		}
	}
	noticePath := filepath.Join(runDir, "REINCARNATION_NOTICE")

	if !waitNoticeAppearance(noticePath, noticeWait, noticePollStep) {
		return
	}
	st, err := os.Stat(noticePath)
	if err != nil || time.Now().Sub(st.ModTime()) > restartDoneFreshWindow {
		return
	}
	log.Infof("[reincarnation] D1 hit: fresh REINCARNATION_NOTICE at %s", noticePath)

	raw, readErr := os.ReadFile(noticePath)
	var meta map[string]string
	if readErr == nil {
		meta = parseNoticeMetadata(raw)
	}
	if meta == nil {
		log.Warnf("[reincarnation] NOTICE archive missing at %s — degraded metadata", noticePath)
	}
	refs, walErr := fetchWALTail(context.Background(), tail, agentName, walTailEventLimit)
	if walErr != nil {
		log.Warnf("[reincarnation] WAL tail query failed: %v — degraded scene block", walErr)
	}
	if ops.wake == nil {
		log.Warnf("[reincarnation] ops wake path is unwired; marker %s kept", noticePath)
		return
	}

	text := buildNoticeText(meta, refs, walErr)
	invID := stableNoticeInvocationID(ops.address, "reincarnation", noticePath, st.ModTime(), raw)
	if err := ops.wake.WakeNotice(context.Background(), ops.address, invID, "reincarnation", tagentmodel.Message{
		Role:    tagentmodel.RoleUser,
		Content: text,
	}); err != nil {
		log.Warnf("[reincarnation] wake of ops session %s failed: %v — marker %s kept for retry",
			ops.address.SessionID, err, noticePath)
		return
	}
	log.Infof("[reincarnation] ops session %s woken with %s (%d WAL events, meta=%v)",
		ops.address.SessionID, invID, len(refs), meta != nil)
	retireNoticeMarker(noticePath, noticeConsumedSuffix, "reincarnation")
}

// maybeConsumeSystemAlert is the one-shot startup hook: wait for the runtime to
// settle, wake the fixed ops target directly with a stable invocation identity,
// and rename run/SYSTEM_ALERT to .consumed only after the host accepts it.
func maybeConsumeSystemAlert(ops noticeOps, runDir string, delay time.Duration) {
	if !filepath.IsAbs(runDir) {
		if exe, err := os.Executable(); err == nil {
			runDir = filepath.Join(filepath.Dir(exe), runDir)
		}
	}
	alertPath := filepath.Join(runDir, "SYSTEM_ALERT")

	time.Sleep(delay)

	st, err := os.Stat(alertPath)
	if err != nil {
		return
	}
	data, err := os.ReadFile(alertPath)
	if err != nil {
		return
	}
	if ops.wake == nil {
		log.Warnf("[system-alert] ops wake path is unwired; marker %s kept", alertPath)
		return
	}

	text := fmt.Sprintf("[System Alert] Detected an unprocessed failure record for the previous generation's restart script (run/SYSTEM_ALERT):\n%s",
		string(data))
	invID := stableNoticeInvocationID(ops.address, "system_alert", alertPath, st.ModTime(), data)
	if err := ops.wake.WakeNotice(context.Background(), ops.address, invID, "system_alert", tagentmodel.Message{
		Role:    tagentmodel.RoleUser,
		Content: text,
	}); err != nil {
		log.Warnf("[system-alert] wake of ops session %s failed: %v — marker %s kept for retry",
			ops.address.SessionID, err, alertPath)
		return
	}
	log.Infof("[system-alert] ops session %s woken with %s (%d bytes)", ops.address.SessionID, invID, len(data))
	retireNoticeMarker(alertPath, systemAlertConsumedSuffix, "system-alert")
}
