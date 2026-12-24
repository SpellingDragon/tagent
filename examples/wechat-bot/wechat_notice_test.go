//go:build crash

// wechat_notice_test.go 钉住启动标记直驱幂等唤醒的崩溃安全：进程在调用失败或
// 标记重命名前被 SIGKILL 后，重启的进程仍由同一标记派生出完全相同的稳定
// InvocationID，并在成功唤醒后将标记重命名为消费后缀。
//
// - 运行: go test -tags crash -run '^TestNoticeSymptomCrashNoLoss$' -count=1 -v
// - 两个窗口: invoke-failed / before-rename，各起一个子进程并 kill -9
package main

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"syscall"
	"testing"
	"time"

	"github.com/SpellingDragon/tagent/api/event"
	"github.com/SpellingDragon/tagent/assembly"
)

// noticeCrashModeEnv, noticeCrashDirEnv and noticeCrashLedgerEnv name the work
// order one crash child reads: the window it stops at, the marker directory and
// the account file it appends its window to.
const (
	noticeCrashModeEnv   = "TAGENT_NOTICE_CRASH_MODE"
	noticeCrashDirEnv    = "TAGENT_NOTICE_CRASH_DIR"
	noticeCrashLedgerEnv = "TAGENT_NOTICE_CRASH_LEDGER"
)

// noticeCrashInvokeFailed and noticeCrashBeforeRename name the two crash windows
// of marker-driven idempotent wakeup: a host refusal that leaves the marker in
// place, and a SIGKILL right after host acceptance before the marker rename.
const (
	noticeCrashInvokeFailed = "invoke-failed"
	noticeCrashBeforeRename = "before-rename"
)

// noticeCrashReadyWait bounds the wait for the child's window account, and
// noticeCrashHoldMax bounds the child's hold for the parent's kill.
const (
	noticeCrashReadyWait = 90 * time.Second
	noticeCrashHoldMax   = 120 * time.Second
)

// TestNoticeSymptomCrashNoLoss pins marker-driven idempotent wakeup across SIGKILL windows.
//   - invoke-failed leaves REINCARNATION_NOTICE intact so the restarted process wakes once and renames it to .notified
//   - before-rename kills the child after Invoke returns and before os.Rename; the restarted process mints the identical InvocationID
//   - a further restart after .notified exists invokes nothing
func TestNoticeSymptomCrashNoLoss(t *testing.T) {
	if mode := os.Getenv(noticeCrashModeEnv); mode != "" {
		noticeCrashChild(t, mode)
		return
	}
	for _, mode := range []string{noticeCrashInvokeFailed, noticeCrashBeforeRename} {
		mode := mode
		t.Run(mode, func(t *testing.T) {
			runNoticeCrashWindow(t, mode)
		})
	}
}

// noticeCrashWindowEntry records the invocation identity observed at a crash window.
type noticeCrashWindowEntry struct {
	Window       string `json:"window"`
	PID          int    `json:"pid"`
	InvocationID string `json:"invocation_id"`
	Refused      bool   `json:"refused,omitempty"`
}

func noticeCrashChild(t *testing.T, mode string) {
	t.Helper()
	dir := os.Getenv(noticeCrashDirEnv)
	ledger := os.Getenv(noticeCrashLedgerEnv)
	ops := opsNoticeAddress(t)
	rig := newNoticeDriveRig(t)

	switch mode {
	case noticeCrashInvokeFailed:
		rig.refuseNext(errors.New("the host refused the startup wake"))
		injectRestartNotice(noticeOps{address: ops, wake: rig.host}, nil, "tagent", dir, 0)
		req := rig.lastRequest(t)
		noticeCrashHold(t, ledger, noticeCrashWindowEntry{
			Window:       mode,
			PID:          os.Getpid(),
			InvocationID: string(req.InvocationID),
			Refused:      true,
		})
	case noticeCrashBeforeRename:
		rig.host.invoke = func(_ context.Context, req assembly.InvokeRequest) (bool, error) {
			noticeCrashHold(t, ledger, noticeCrashWindowEntry{
				Window:       mode,
				PID:          os.Getpid(),
				InvocationID: string(req.InvocationID),
			})
			return false, nil
		}
		injectRestartNotice(noticeOps{address: ops, wake: rig.host}, nil, "tagent", dir, 0)
		t.Fatalf("before-rename returned instead of holding for SIGKILL")
	default:
		t.Fatalf("unknown crash window %q", mode)
	}
}

func runNoticeCrashWindow(t *testing.T, mode string) {
	t.Helper()
	dir := t.TempDir()
	marker := writeNoticeMarker(t, dir, "REINCARNATION_NOTICE", "pid: 42\ngen: 2\n")
	ledger := filepath.Join(dir, "windows.jsonl")

	child := startNoticeCrashChild(t, mode, dir, ledger)
	t.Cleanup(child.stop)
	entry := child.waitWindow(t, mode)
	child.kill(t)

	if entry.PID != child.pid || entry.InvocationID == "" {
		t.Fatalf("window %q recorded invalid account %+v (child pid=%d)", mode, entry, child.pid)
	}
	if entry.Refused != (mode == noticeCrashInvokeFailed) {
		t.Fatalf("window %q refused = %v, want %v", mode, entry.Refused, mode == noticeCrashInvokeFailed)
	}
	noticeCrashMarkerState(t, marker, false)

	ops := opsNoticeAddress(t)
	rig := newNoticeDriveRig(t)
	injectRestartNotice(noticeOps{address: ops, wake: rig.host}, nil, "tagent", dir, 0)
	req := rig.lastRequest(t)
	if string(req.InvocationID) != entry.InvocationID {
		t.Fatalf("restarted InvocationID = %q, want stable %q", req.InvocationID, entry.InvocationID)
	}
	if req.Address != ops || req.TriggerSource != "reincarnation" {
		t.Fatalf("restarted request = (addr=%v source=%q), want (%v reincarnation)", req.Address, req.TriggerSource, ops)
	}
	if got := req.InputMeta[0][event.MetaKeyNoticeSource]; got != "reincarnation" {
		t.Fatalf("restarted notice source meta = %q, want reincarnation", got)
	}
	noticeCrashMarkerState(t, marker, true)

	injectRestartNotice(noticeOps{address: ops, wake: rig.host}, nil, "tagent", dir, 0)
	if got := rig.turns("[转世通报]"); got != 1 {
		t.Fatalf("turns after marker retirement = %d, want 1", got)
	}
}

func noticeCrashMarkerState(t *testing.T, marker string, consumed bool) {
	t.Helper()
	_, sourceErr := os.Stat(marker)
	_, consumedErr := os.Stat(marker + noticeConsumedSuffix)
	if consumed {
		if !os.IsNotExist(sourceErr) {
			t.Fatalf("source marker %s survived retirement (stat err %v)", marker, sourceErr)
		}
		if consumedErr != nil {
			t.Fatalf("consumed marker %s missing: %v", marker+noticeConsumedSuffix, consumedErr)
		}
		return
	}
	if sourceErr != nil {
		t.Fatalf("source marker %s disappeared before retirement: %v", marker, sourceErr)
	}
	if !os.IsNotExist(consumedErr) {
		t.Fatalf("consumed marker %s exists before retirement (stat err %v)", marker+noticeConsumedSuffix, consumedErr)
	}
}

type noticeCrashChildProcess struct {
	cmd     *exec.Cmd
	pid     int
	ledger  string
	output  bytes.Buffer
	done    chan struct{}
	waitErr error
}

func startNoticeCrashChild(t *testing.T, mode, dir, ledger string) *noticeCrashChildProcess {
	t.Helper()
	child := &noticeCrashChildProcess{ledger: ledger, done: make(chan struct{})}
	child.cmd = exec.Command(os.Args[0], "-test.run=^TestNoticeSymptomCrashNoLoss$", "-test.timeout=5m")
	child.cmd.Env = append(os.Environ(),
		noticeCrashModeEnv+"="+mode,
		noticeCrashDirEnv+"="+dir,
		noticeCrashLedgerEnv+"="+ledger,
	)
	child.cmd.Stdout = &child.output
	child.cmd.Stderr = &child.output
	if err := child.cmd.Start(); err != nil {
		t.Fatalf("start crash child: %v", err)
	}
	child.pid = child.cmd.Process.Pid
	go func() {
		child.waitErr = child.cmd.Wait()
		close(child.done)
	}()
	return child
}

func (c *noticeCrashChildProcess) waitWindow(t *testing.T, window string) noticeCrashWindowEntry {
	t.Helper()
	deadline := time.Now().Add(noticeCrashReadyWait)
	for {
		if entry, ok := noticeCrashLedgerEntry(c.ledger, window); ok {
			return entry
		}
		select {
		case <-c.done:
			t.Fatalf("child ended before %q window: %v\n%s", window, c.waitErr, c.output.String())
		default:
		}
		if time.Now().After(deadline) {
			c.stop()
			t.Fatalf("child reached no %q window within %s\n%s", window, noticeCrashReadyWait, c.output.String())
		}
		time.Sleep(20 * time.Millisecond)
	}
}

func (c *noticeCrashChildProcess) kill(t *testing.T) {
	t.Helper()
	select {
	case <-c.done:
		t.Fatalf("child ended before kill: %v\n%s", c.waitErr, c.output.String())
	default:
	}
	if err := c.cmd.Process.Kill(); err != nil {
		<-c.done
		t.Fatalf("kill -9 child %d: %v; ended with %v\n%s", c.pid, err, c.waitErr, c.output.String())
	}
	<-c.done
	status, ok := c.cmd.ProcessState.Sys().(syscall.WaitStatus)
	if !ok || !status.Signaled() || status.Signal() != syscall.SIGKILL {
		t.Fatalf("child state = %+v, want SIGKILL", c.cmd.ProcessState)
	}
	if strings.Contains(c.output.String(), "DATA RACE") {
		t.Fatalf("child reported DATA RACE: %s", c.output.String())
	}
}

func (c *noticeCrashChildProcess) stop() {
	select {
	case <-c.done:
		return
	default:
	}
	_ = c.cmd.Process.Kill()
	<-c.done
}

func noticeCrashHold(t *testing.T, ledger string, entry noticeCrashWindowEntry) {
	t.Helper()
	if err := noticeCrashAccount(ledger, entry); err != nil {
		t.Fatalf("account %q window: %v", entry.Window, err)
	}
	<-time.After(noticeCrashHoldMax)
	t.Fatalf("parent never killed process at %q window", entry.Window)
}

func noticeCrashAccount(path string, entry noticeCrashWindowEntry) error {
	body, err := json.Marshal(entry)
	if err != nil {
		return err
	}
	file, err := os.OpenFile(path, os.O_APPEND|os.O_CREATE|os.O_WRONLY, 0o644)
	if err != nil {
		return err
	}
	defer file.Close()
	if _, err := file.Write(append(body, '\n')); err != nil {
		return err
	}
	return file.Sync()
}

func noticeCrashLedgerEntry(path, window string) (noticeCrashWindowEntry, bool) {
	data, err := os.ReadFile(path)
	if err != nil {
		return noticeCrashWindowEntry{}, false
	}
	for _, line := range strings.Split(string(data), "\n") {
		if strings.TrimSpace(line) == "" {
			continue
		}
		var entry noticeCrashWindowEntry
		if err := json.Unmarshal([]byte(line), &entry); err != nil {
			continue
		}
		if entry.Window == window {
			return entry, true
		}
	}
	return noticeCrashWindowEntry{}, false
}
