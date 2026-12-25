package exec

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	osexec "os/exec"
	osuser "os/user"
	"path/filepath"
	"reflect"
	"strings"
	"testing"
	"time"
)

// TestTmuxExecutorRunsCommand pins the life of one real tmux execution.
// - start runs echo smoke-exec-marker inside a session of its own
// - capture answers the marker, the first poll watches, and quiet reaches stable
// - stop is confirmed and the session is observed dead afterwards
func TestTmuxExecutorRunsCommand(t *testing.T) {
	if !IsTmuxAvailable() {
		t.Skip("tmux is not available on this system")
	}
	isolateTmuxServer(t)
	executor, err := newTestTmuxExecutor()
	if err != nil {
		t.Fatalf("executor construction = %v, want a tmux executor", err)
	}
	ctx := context.Background()
	key := tmuxTestKey()
	decl := ExecutionDecl{Command: "echo", Args: []string{"smoke-exec-marker"}, Resource: key}
	if _, err := executor.Start(ctx, decl); err != nil {
		t.Fatalf("start = %v", err)
	}
	t.Cleanup(func() { _, _ = executor.Stop(context.Background(), key) })

	frame, err := executor.Capture(ctx, key)
	if err != nil {
		t.Fatalf("capture = %v", err)
	}
	if !strings.Contains(string(frame), "smoke-exec-marker") {
		t.Fatalf("captured frame = %q, want smoke-exec-marker", frame)
	}

	monitor := NewMonitor(executor, MonitorConfig{
		Interval:         100 * time.Millisecond,
		StableDuration:   300 * time.Millisecond,
		FakeDeadDuration: 5 * time.Second,
	})
	first, err := monitor.Poll(ctx, key)
	if err != nil {
		t.Fatalf("first poll = %v", err)
	}
	if first != MonitorWatch {
		t.Fatalf("first poll = %q, want %q", first, MonitorWatch)
	}
	waitForMonitorStatus(t, monitor, key, MonitorStable, 3*time.Second)

	evidence, err := executor.Stop(ctx, key)
	if err != nil {
		t.Fatalf("stop = %v", err)
	}
	if !evidence.Confirmed {
		t.Fatalf("stop evidence = %+v, want a confirmed stop", evidence)
	}
	probe, err := executor.Probe(ctx, key)
	if err != nil {
		t.Fatalf("probe after stop = %v", err)
	}
	if probe.State != ProbeDead {
		t.Fatalf("probe after stop = %v, want %v", probe.State, ProbeDead)
	}
}

// TestTmuxExecutorKeepsImmediateExitStatus pins the order a start applies its exit-retaining option in.
// - a command that ends at once still leaves its pane and its output behind, so the session is listed and the frame carries the marker
// - stop answers the recorded status instead of reporting an unobserved ending
// - the record beside the session is removed by the stop that read the kept status
func TestTmuxExecutorKeepsImmediateExitStatus(t *testing.T) {
	if !IsTmuxAvailable() {
		t.Skip("tmux is not available on this system")
	}
	isolateTmuxServer(t)
	executor, err := newTestTmuxExecutor()
	if err != nil {
		t.Fatalf("executor construction = %v, want a tmux executor", err)
	}
	ctx := context.Background()
	key := tmuxTestKey()
	decl := ExecutionDecl{Command: "sh", Args: []string{"-c", "echo smoke-now-marker; exit 7"}, Resource: key}
	if _, err := executor.Start(ctx, decl); err != nil {
		t.Fatalf("start = %v", err)
	}
	t.Cleanup(func() { _, _ = executor.Stop(context.Background(), key) })

	deadline := time.Now().Add(5 * time.Second)
	for {
		probe, err := executor.Probe(ctx, key)
		if err != nil {
			t.Fatalf("probe = %v", err)
		}
		if probe.State == ProbeDead {
			break
		}
		if !time.Now().Before(deadline) {
			t.Fatalf("the immediate exit was never observed (last state=%v)", probe.State)
		}
		time.Sleep(10 * time.Millisecond)
	}
	names, err := executor.sessionNames(ctx, nil)
	if err != nil {
		t.Fatalf("list the sessions after the exit = %v", err)
	}
	if !containsName(names, key.Key) {
		t.Fatalf("the session %s left the list beside its ended pane: the pane was not kept", key.Key)
	}
	frame, err := executor.Capture(ctx, key)
	if err != nil {
		t.Fatalf("capture the immediate exit = %v", err)
	}
	if !strings.Contains(string(frame), "smoke-now-marker") {
		t.Fatalf("captured frame = %q, want the marker of a command that ended at once", frame)
	}
	record := generationRecordPath(t, executor, key)
	evidence, err := executor.Stop(ctx, key)
	if err != nil {
		t.Fatalf("stop = %v", err)
	}
	if !evidence.Confirmed {
		t.Fatalf("stop evidence = %+v, want a confirmed stop", evidence)
	}
	if evidence.ExitCode != 7 {
		t.Fatalf("stop exit code = %d, want the recorded 7", evidence.ExitCode)
	}
	if _, err := os.Stat(record); !errors.Is(err, os.ErrNotExist) {
		t.Fatalf("the record after a stop that read the kept status = %v, want it removed", err)
	}
}

// TestTmuxStopReadsTheStatusTheRecordKept pins the status a tmux did not keep.
// - a command that exits 7 runs in a kept pane, and the pane is observed dead
// - the pane-death read answers a dead pane with no status, as a tmux that lost the ending does
// - the stop answers the recorded 7 and removes the record it read
func TestTmuxStopReadsTheStatusTheRecordKept(t *testing.T) {
	if !IsTmuxAvailable() {
		t.Skip("tmux is not available on this system")
	}
	isolateTmuxServer(t)
	executor, err := newTestTmuxExecutor()
	if err != nil {
		t.Fatalf("executor construction = %v, want a tmux executor", err)
	}
	ctx := context.Background()
	key := tmuxTestKey()
	decl := ExecutionDecl{Command: "sh", Args: []string{"-c", "echo record-marker; exit 7"}, Resource: key}
	if _, err := executor.Start(ctx, decl); err != nil {
		t.Fatalf("start = %v", err)
	}
	t.Cleanup(func() { _, _ = executor.Stop(context.Background(), key) })
	waitForPaneDead(t, executor, key)
	record := generationRecordPath(t, executor, key)
	if _, err := os.Stat(record); err != nil {
		t.Fatalf("the record beside the session = %v, want the status the wrapper wrote", err)
	}
	hideStatusBesideThePane(t)
	evidence, err := executor.Stop(ctx, key)
	if err != nil {
		t.Fatalf("stop beside a pane that kept no status = %v", err)
	}
	if !evidence.Confirmed {
		t.Fatalf("stop evidence = %+v, want a confirmed stop", evidence)
	}
	if evidence.ExitCode != 7 {
		t.Fatalf("stop exit code = %d, want the recorded 7", evidence.ExitCode)
	}
	if _, err := os.Stat(record); !errors.Is(err, os.ErrNotExist) {
		t.Fatalf("the record after the stop = %v, want it removed as it was read", err)
	}
}

// TestTmuxStopKeepsTheUnobservedStatusBesideNoRecord pins the status neither side kept.
// - a command that exits 7 runs in a kept pane, and the pane is observed dead
// - the pane-death read keeps no status and the record beside the session is gone
// - the stop answers the unobserved -1 instead of the 7 this session ended with
func TestTmuxStopKeepsTheUnobservedStatusBesideNoRecord(t *testing.T) {
	if !IsTmuxAvailable() {
		t.Skip("tmux is not available on this system")
	}
	isolateTmuxServer(t)
	executor, err := newTestTmuxExecutor()
	if err != nil {
		t.Fatalf("executor construction = %v, want a tmux executor", err)
	}
	ctx := context.Background()
	key := tmuxTestKey()
	decl := ExecutionDecl{Command: "sh", Args: []string{"-c", "echo record-marker; exit 7"}, Resource: key}
	if _, err := executor.Start(ctx, decl); err != nil {
		t.Fatalf("start = %v", err)
	}
	t.Cleanup(func() { _, _ = executor.Stop(context.Background(), key) })
	waitForPaneDead(t, executor, key)
	record := generationRecordPath(t, executor, key)
	if _, err := os.Stat(record); err != nil {
		t.Fatalf("the record beside the session = %v, want the status the wrapper wrote", err)
	}
	if err := os.Remove(record); err != nil {
		t.Fatalf("remove the record beside the session = %v", err)
	}
	hideStatusBesideThePane(t)
	evidence, err := executor.Stop(ctx, key)
	if err != nil {
		t.Fatalf("stop beside a pane and a record that both kept no status = %v", err)
	}
	if !evidence.Confirmed {
		t.Fatalf("stop evidence = %+v, want a confirmed stop", evidence)
	}
	if evidence.ExitCode != -1 {
		t.Fatalf("stop exit code = %d, want the unobserved -1", evidence.ExitCode)
	}
}

// TestTmuxSessionListRetriesBusyServer pins the re-read of a session list a busy server refused.
// - the first list answers the verdict of a server that is not running
// - the list is read again rather than read as empty, so the running session is still named
func TestTmuxSessionListRetriesBusyServer(t *testing.T) {
	if !IsTmuxAvailable() {
		t.Skip("tmux is not available on this system")
	}
	isolateTmuxServer(t)
	real, err := osexec.LookPath("tmux")
	if err != nil {
		t.Skip("tmux is not available on this system")
	}
	ctx := context.Background()
	key := tmuxTestKey()
	if err := osexec.Command(real, "new-session", "-d", "-s", key.Key, "sleep", "30").Run(); err != nil {
		t.Fatalf("open the probe session = %v", err)
	}
	t.Cleanup(func() { _ = osexec.Command(real, "kill-session", "-t", key.Key).Run() })

	dir := t.TempDir()
	shim := filepath.Join(dir, "tmux")
	script := "#!/bin/sh\n" +
		"if [ \"$1\" = \"list-sessions\" ] && [ ! -e \"$TMUX_REFUSED_ONCE\" ]; then\n" +
		"  : > \"$TMUX_REFUSED_ONCE\"\n" +
		"  echo 'no server running on /tmp/tmux-1001/default' >&2\n" +
		"  exit 1\n" +
		"fi\n" +
		"exec \"$TMUX_REAL_BINARY\" \"$@\"\n"
	if err := os.WriteFile(shim, []byte(script), 0o755); err != nil {
		t.Fatalf("write the tmux shim = %v", err)
	}
	refused := filepath.Join(dir, "refused")
	t.Setenv("PATH", dir)
	t.Setenv("TMUX_REFUSED_ONCE", refused)
	t.Setenv("TMUX_REAL_BINARY", real)

	executor := &TmuxExecutor{}
	names, err := executor.sessionNames(ctx, nil)
	if err != nil {
		t.Fatalf("list the sessions beside the refused read = %v", err)
	}
	if !containsName(names, key.Key) {
		t.Fatalf("the session names = %v, want the running %s named despite the refused read", names, key.Key)
	}
	if _, err := os.Stat(refused); err != nil {
		t.Fatalf("the shim never refused a read: %v", err)
	}
}

// TestTmuxStopConfirmsBesideAServerThatLeft pins the verdict of a server that left while a client waited.
// - the session list answers the exit of the server that held the sessions instead of a name list
// - the stop is confirmed with the status unobserved, so a release beside a gone server names no held resource
func TestTmuxStopConfirmsBesideAServerThatLeft(t *testing.T) {
	if !IsTmuxAvailable() {
		t.Skip("tmux is not available on this system")
	}
	isolateTmuxServer(t)
	real, err := osexec.LookPath("tmux")
	if err != nil {
		t.Skip("tmux is not available on this system")
	}
	dir := t.TempDir()
	shim := filepath.Join(dir, "tmux")
	script := "#!/bin/sh\n" +
		"if [ \"$1\" = \"list-sessions\" ]; then\n" +
		"  echo 'server exited unexpectedly' >&2\n" +
		"  exit 1\n" +
		"fi\n" +
		"exec \"$TMUX_REAL_BINARY\" \"$@\"\n"
	if err := os.WriteFile(shim, []byte(script), 0o755); err != nil {
		t.Fatalf("write the tmux shim = %v", err)
	}
	t.Setenv("PATH", dir)
	t.Setenv("TMUX_REAL_BINARY", real)

	executor := &TmuxExecutor{}
	evidence, err := executor.Stop(context.Background(), tmuxTestKey())
	if err != nil {
		t.Fatalf("stop beside a server that left = %v", err)
	}
	if !evidence.Confirmed {
		t.Fatalf("stop evidence = %+v, want the gone server read as a confirmed stop", evidence)
	}
	if evidence.ExitCode != -1 {
		t.Fatalf("stop exit code = %d, want the unobserved -1", evidence.ExitCode)
	}
}

// TestTmuxStopNamesAReadThatFailedBesideTheServer pins the line between a gone server and a failed read.
// - a list that fails with a verdict other than the server leaving is not read as an absent server
// - the stop answers that failure with the resource unconfirmed instead of reporting a release
func TestTmuxStopNamesAReadThatFailedBesideTheServer(t *testing.T) {
	if !IsTmuxAvailable() {
		t.Skip("tmux is not available on this system")
	}
	isolateTmuxServer(t)
	dir := t.TempDir()
	shim := filepath.Join(dir, "tmux")
	script := "#!/bin/sh\n" +
		"echo 'usage: tmux [-2CDlNuUVv] [-c shell-command] [-f file] [-L socket-name]' >&2\n" +
		"exit 1\n"
	if err := os.WriteFile(shim, []byte(script), 0o755); err != nil {
		t.Fatalf("write the tmux shim = %v", err)
	}
	t.Setenv("PATH", dir)

	executor := &TmuxExecutor{}
	evidence, err := executor.Stop(context.Background(), tmuxTestKey())
	if err == nil {
		t.Fatalf("stop beside a failed read = %+v, want the read failure named", evidence)
	}
	if evidence.Confirmed {
		t.Fatalf("stop evidence = %+v, want the resource left unconfirmed", evidence)
	}
}

// TestMonitorSuspectAfterQuiet pins the fake-dead classification of one live session.
// - a session running sleep records no frame, so the first poll only watches
// - quiet past the fake-dead threshold of its rhythm is reported as suspect
func TestMonitorSuspectAfterQuiet(t *testing.T) {
	if !IsTmuxAvailable() {
		t.Skip("tmux is not available on this system")
	}
	isolateTmuxServer(t)
	executor, err := newTestTmuxExecutor()
	if err != nil {
		t.Fatalf("executor construction = %v, want a tmux executor", err)
	}
	ctx := context.Background()
	key := tmuxTestKey()
	decl := ExecutionDecl{Command: "sleep", Args: []string{"5"}, Resource: key}
	if _, err := executor.Start(ctx, decl); err != nil {
		t.Fatalf("start = %v", err)
	}
	t.Cleanup(func() { _, _ = executor.Stop(context.Background(), key) })

	monitor := NewMonitor(executor, MonitorConfig{
		Interval:         100 * time.Millisecond,
		StableDuration:   250 * time.Millisecond,
		FakeDeadDuration: 500 * time.Millisecond,
	})
	first, err := monitor.Poll(ctx, key)
	if err != nil {
		t.Fatalf("first poll = %v", err)
	}
	if first != MonitorWatch {
		t.Fatalf("first poll = %q, want %q", first, MonitorWatch)
	}
	waitForMonitorStatus(t, monitor, key, MonitorSuspect, 3*time.Second)
}

// TestExecWithoutTmuxNamesRefusal pins the construction refusal of a system without tmux.
// - an injected availability probe answers no tmux and the construction names ErrTmuxUnavailable
// - a PATH carrying no tmux binary refuses the same way, without panicking
func TestExecWithoutTmuxNamesRefusal(t *testing.T) {
	t.Run("injected probe", func(t *testing.T) {
		executor, err := newTmuxExecutor(func() bool { return false }, "")
		if executor != nil {
			t.Fatalf("executor = %+v, want none", executor)
		}
		if !errors.Is(err, ErrTmuxUnavailable) {
			t.Fatalf("construction = %v, want ErrTmuxUnavailable", err)
		}
	})
	t.Run("path without tmux", func(t *testing.T) {
		t.Setenv("PATH", t.TempDir())
		executor, err := newTestTmuxExecutor()
		if executor != nil {
			t.Fatalf("executor = %+v, want none", executor)
		}
		if !errors.Is(err, ErrTmuxUnavailable) {
			t.Fatalf("construction = %v, want ErrTmuxUnavailable", err)
		}
	})
}

// TestRunToolExecutesThroughTmuxExecutor pins the tool face over the real tmux executor.
// - exec_run acquires one session and runs the command the arguments declare
// - the answer carries the marker the captured frame holds
func TestRunToolExecutesThroughTmuxExecutor(t *testing.T) {
	if !IsTmuxAvailable() {
		t.Skip("tmux is not available on this system")
	}
	isolateTmuxServer(t)
	executor, err := newTestTmuxExecutor()
	if err != nil {
		t.Fatalf("executor construction = %v", err)
	}
	manager := NewManager(executor)
	key := tmuxTestKey()
	t.Cleanup(func() { _, _ = manager.Release(context.Background(), key) })
	args, err := json.Marshal(map[string]any{
		"command":  "echo",
		"args":     []string{"smoke-exec-marker"},
		"kind":     KindTmux,
		"resource": key.Key,
	})
	if err != nil {
		t.Fatalf("arguments = %v", err)
	}
	answer, err := NewRunTool(manager).Call(context.Background(), args)
	if err != nil {
		t.Fatalf("exec_run = %v", err)
	}
	if !strings.Contains(fmt.Sprint(answer), "smoke-exec-marker") {
		t.Fatalf("exec_run answer = %q, want smoke-exec-marker", answer)
	}
}

// isolateTmuxServer points this test at a tmux server of its own: another
// package finishing the shared server must not take the sessions under test
// with it, and the socket directory stays short enough for the platform limit.
func isolateTmuxServer(t *testing.T) {
	t.Helper()
	dir, err := os.MkdirTemp("/tmp", "tagent-tmux-")
	if err != nil {
		t.Fatalf("create the private tmux directory: %v", err)
	}
	t.Cleanup(func() { _ = os.RemoveAll(dir) })
	t.Setenv("TMUX_TMPDIR", dir)
}

// waitForPaneDead observes one execution until its pane is reported dead, and
// fails the test when the ending is not observed inside the wait.
func waitForPaneDead(t *testing.T, executor *TmuxExecutor, key ResourceKey) {
	t.Helper()
	deadline := time.Now().Add(5 * time.Second)
	for {
		probe, err := executor.Probe(context.Background(), key)
		if err != nil {
			t.Fatalf("probe = %v", err)
		}
		if probe.State == ProbeDead {
			return
		}
		if !time.Now().Before(deadline) {
			t.Fatalf("the ending was never observed (last state=%v)", probe.State)
		}
		time.Sleep(10 * time.Millisecond)
	}
}

// hideStatusBesideThePane points this test at a tmux whose pane-death read keeps
// no status: a dead pane keeps answering as dead with the status unread, as a
// tmux that lost the ending does, and every other call reaches the real binary.
func hideStatusBesideThePane(t *testing.T) {
	t.Helper()
	real, err := osexec.LookPath("tmux")
	if err != nil {
		t.Skip("tmux is not available on this system")
	}
	dir := t.TempDir()
	shim := filepath.Join(dir, "tmux")
	script := "#!/bin/sh\n" +
		"if [ \"$1\" = \"display-message\" ] && [ \"$5\" = \"#{pane_dead} #{pane_dead_status}\" ]; then\n" +
		"  echo 1\n" +
		"  exit 0\n" +
		"fi\n" +
		"exec \"$TMUX_REAL_BINARY\" \"$@\"\n"
	if err := os.WriteFile(shim, []byte(script), 0o755); err != nil {
		t.Fatalf("write the tmux shim = %v", err)
	}
	t.Setenv("PATH", dir)
	t.Setenv("TMUX_REAL_BINARY", real)
}

// generationRecordPath names the exit record the executor bound to the current
// generation of one key: the record's file name carries the generation token.
func generationRecordPath(t *testing.T, executor *TmuxExecutor, key ResourceKey) string {
	t.Helper()
	generation, ok := executor.generationOf(key)
	if !ok {
		t.Fatalf("the executor keeps no generation for %s", key)
	}
	path, err := exitRecordPath(key.Key, generation.token)
	if err != nil {
		t.Fatalf("name the exit record = %v", err)
	}
	return path
}

// tmuxTestKey returns a tmux resource key whose session name belongs to this
// test run.
func tmuxTestKey() ResourceKey {
	return ResourceKey{Kind: KindTmux, Key: fmt.Sprintf("tagent-test-%d", time.Now().UnixNano())}
}

// waitForMonitorStatus polls one execution until the wanted classification or
// the deadline.
func waitForMonitorStatus(t *testing.T, monitor *Monitor, key ResourceKey, want MonitorStatus, timeout time.Duration) MonitorStatus {
	t.Helper()
	deadline := time.Now().Add(timeout)
	var last MonitorStatus
	for time.Now().Before(deadline) {
		status, err := monitor.Poll(context.Background(), key)
		if err != nil {
			t.Fatalf("monitor poll = %v", err)
		}
		last = status
		if status == want {
			return status
		}
		time.Sleep(25 * time.Millisecond)
	}
	t.Fatalf("monitor status = %q after %s, want %q", last, timeout, want)
	return last
}

// TestDeferredTmuxExecutorForCurrentUserRunsDirect pins the direct tmux path for the host process's effective user.
// - binding the effective user by username runs directly over tmux without account switching
// - binding the effective user by numeric UID resolves to the direct host path without sudo or -L
func TestDeferredTmuxExecutorForCurrentUserRunsDirect(t *testing.T) {
	if !IsTmuxAvailable() {
		t.Skip("tmux is not available on this system")
	}
	cur, err := osuser.Current()
	if err != nil {
		t.Skipf("os/user.Current unavailable: %v", err)
	}
	isolateTmuxServer(t)

	t.Run("username_runs_direct", func(t *testing.T) {
		executor := NewDeferredTmuxExecutorForUser(cur.Username)
		ctx := context.Background()
		key := tmuxTestKey()
		decl := ExecutionDecl{
			Command:  "echo",
			Args:     []string{"same-user-direct-ok"},
			User:     cur.Username,
			Resource: key,
		}
		if _, err := executor.Start(ctx, decl); err != nil {
			t.Fatalf("start for current user %q = %v", cur.Username, err)
		}
		t.Cleanup(func() { _, _ = executor.Stop(context.Background(), key) })

		frame, err := executor.Capture(ctx, key)
		if err != nil {
			t.Fatalf("capture for current user %q = %v", cur.Username, err)
		}
		if !strings.Contains(string(frame), "same-user-direct-ok") {
			t.Fatalf("captured frame = %q, want same-user-direct-ok", frame)
		}
		evidence, err := executor.Stop(ctx, key)
		if err != nil || !evidence.Confirmed {
			t.Fatalf("stop = (%+v, %v), want confirmed stop", evidence, err)
		}
	})

	t.Run("uid_resolves_to_direct_path", func(t *testing.T) {
		executor := &TmuxExecutor{user: cur.Uid, gens: map[ResourceKey]tmuxGeneration{}}
		target, err := executor.resolveTargetForDecl(cur.Uid)
		if err != nil || target != nil {
			t.Fatalf("resolveTargetForDecl(%q) = (%+v, %v), want (nil, nil)", cur.Uid, target, err)
		}
		cmd, usedSudo, err := executor.prepareTmuxCommand(context.Background(), target, []string{"list-sessions"})
		if err != nil || usedSudo {
			t.Fatalf("prepareTmuxCommand(nil) = (usedSudo=%v, err=%v), want direct tmux", usedSudo, err)
		}
		if !reflect.DeepEqual(cmd.Args, []string{"tmux", "list-sessions"}) {
			t.Fatalf("cmd.Args = %v, want [tmux list-sessions]", cmd.Args)
		}
	})
}

// TestTmuxExecutorFailClosedOnUnavailableUser pins fail-closed refusal for unavailable operating-system accounts.
// - missing accounts, unsafe username syntax, and conflicting bound/declared users return ErrExecUserUnavailable
func TestTmuxExecutorFailClosedOnUnavailableUser(t *testing.T) {
	const missingUser = "tagent_nonexistent_os_user_99"
	ctx := context.Background()

	t.Run("missing_os_user_on_start", func(t *testing.T) {
		var invoked int
		executor := &TmuxExecutor{
			user: missingUser,
			runCmd: func(*osexec.Cmd) (string, string, error) {
				invoked++
				return "", "", nil
			},
			gens: map[ResourceKey]tmuxGeneration{},
		}
		_, err := executor.Start(ctx, ExecutionDecl{
			Command:  "echo",
			Args:     []string{"never-run"},
			User:     missingUser,
			Resource: ResourceKey{Kind: KindTmux, Key: "missing-user-start"},
		})
		if !errors.Is(err, ErrExecUserUnavailable) {
			t.Fatalf("start error = %v, want ErrExecUserUnavailable", err)
		}
		if invoked != 0 {
			t.Fatalf("tmux command invocations = %d, want 0 when account lookup fails", invoked)
		}
	})

	t.Run("missing_os_user_via_deferred_and_run_tool", func(t *testing.T) {
		if !IsTmuxAvailable() {
			t.Skip("tmux is not available on this system")
		}
		executor := NewDeferredTmuxExecutorForUser(missingUser)
		_, err := executor.Start(ctx, ExecutionDecl{
			Command:  "echo",
			Args:     []string{"never-run"},
			User:     missingUser,
			Resource: ResourceKey{Kind: KindTmux, Key: "missing-user-deferred"},
		})
		if !errors.Is(err, ErrExecUserUnavailable) {
			t.Fatalf("deferred start error = %v, want ErrExecUserUnavailable", err)
		}

		manager := NewManager(executor)
		run := NewRunTool(manager, WithRunUser(missingUser))
		raw, err := json.Marshal(map[string]any{
			"command":  "echo",
			"args":     []string{"never-run"},
			"kind":     KindTmux,
			"resource": "missing-user-tool",
		})
		if err != nil {
			t.Fatalf("marshal args = %v", err)
		}
		_, err = run.Call(ctx, raw)
		if !errors.Is(err, ErrExecUserUnavailable) {
			t.Fatalf("exec_run error = %v, want ErrExecUserUnavailable", err)
		}
	})

	t.Run("invalid_username_syntax", func(t *testing.T) {
		for _, bad := range []string{"-root", "root;id", "$", "bad user", "a/b", "a$b"} {
			executor := &TmuxExecutor{user: bad, gens: map[ResourceKey]tmuxGeneration{}}
			_, err := executor.Start(ctx, ExecutionDecl{
				Command:  "echo",
				User:     bad,
				Resource: ResourceKey{Kind: KindTmux, Key: "bad-user"},
			})
			if !errors.Is(err, ErrExecUserUnavailable) {
				t.Fatalf("start for invalid user %q = %v, want ErrExecUserUnavailable", bad, err)
			}
		}
	})

	t.Run("conflicting_declaration_and_bound_user", func(t *testing.T) {
		executor := &TmuxExecutor{user: "worker-a", gens: map[ResourceKey]tmuxGeneration{}}
		_, err := executor.Start(ctx, ExecutionDecl{
			Command:  "echo",
			User:     "worker-b",
			Resource: ResourceKey{Kind: KindTmux, Key: "conflict-user"},
		})
		if !errors.Is(err, ErrExecUserUnavailable) {
			t.Fatalf("start for conflicting user = %v, want ErrExecUserUnavailable", err)
		}
	})
}

// TestTmuxExecutorCrossAccountCommandConstructionAndFailClosed pins privileged credential drop and non-privileged sudo -n switching.
// - privileged euid=0 drops kernel credentials and isolates the -L socket without leaking host tmux env
// - non-privileged euid!=0 invokes sudo -n -H -u with numeric UID resolution and never falls back on failure
func TestTmuxExecutorCrossAccountCommandConstructionAndFailClosed(t *testing.T) {
	hostUser := &osuser.User{Uid: "1000", Gid: "1000", Username: "hostuser", HomeDir: "/home/hostuser"}
	workerUser := &osuser.User{Uid: "1001", Gid: "1002", Username: "svc.worker", HomeDir: "/home/svc.worker"}
	ctx := context.Background()

	newMockExecutor := func(boundUser string, euid int, run func(*osexec.Cmd) (string, string, error)) *TmuxExecutor {
		return &TmuxExecutor{
			startWindow:   50 * time.Millisecond,
			pollInterval:  5 * time.Millisecond,
			commandWindow: time.Second,
			user:          boundUser,
			currentUser:   func() (*osuser.User, error) { return hostUser, nil },
			lookupUser: func(name string) (*osuser.User, error) {
				if name == workerUser.Username {
					return workerUser, nil
				}
				return nil, osuser.UnknownUserError(name)
			},
			lookupUserID: func(uid string) (*osuser.User, error) {
				if uid == workerUser.Uid {
					return workerUser, nil
				}
				return nil, osuser.UnknownUserIdError(1001)
			},
			geteuid: func() int { return euid },
			runCmd:  run,
			gens:    map[ResourceKey]tmuxGeneration{},
		}
	}

	t.Run("privileged_euid_zero_drops_credentials_and_isolates_socket", func(t *testing.T) {
		t.Setenv("TMUX", "/tmp/tmux-0/host,1,0")
		t.Setenv("TMUX_TMPDIR", "/tmp/host-private")
		t.Setenv("PATH", "/usr/bin:/bin")
		t.Setenv("TERM", "xterm-256color")
		t.Setenv("LANG", "C.UTF-8")

		var cmds []*osexec.Cmd
		var sessionAlive, paneDead bool
		var markerLine string
		executor := newMockExecutor(workerUser.Username, 0, func(cmd *osexec.Cmd) (string, string, error) {
			cmds = append(cmds, cmd)
			if len(cmd.Args) < 4 {
				return "", "short args", errors.New("exit status 1")
			}
			subcmd := cmd.Args[3]
			switch subcmd {
			case "list-sessions":
				if !sessionAlive {
					return "", "no server running on /tmp/tmux-1001/tagent-svc_worker", errors.New("exit status 1")
				}
				return "job-priv\n", "", nil
			case "new-session":
				sessionAlive = true
				return "", "", nil
			case "set-option":
				return "", "", nil
			case "show-options":
				return "on\n", "", nil
			case "respawn-pane":
				shellLine := cmd.Args[len(cmd.Args)-1]
				if strings.Contains(shellLine, tmuxExitRecordDir) {
					t.Errorf("cross-account respawn-pane wrote host exit record: %q", shellLine)
				}
				if start := strings.Index(shellLine, generationMarkerPrefix); start >= 0 {
					rest := shellLine[start:]
					if end := strings.Index(rest, generationMarkerSuffix); end >= 0 {
						markerLine = rest[:end+len(generationMarkerSuffix)]
					}
				}
				return "", "", nil
			case "capture-pane":
				return markerLine + "\nworker-output\n" + markerLine + "\n", "", nil
			case "display-message":
				format := cmd.Args[len(cmd.Args)-1]
				if strings.Contains(format, "pane_dead_status") {
					return "1 7\n", "", nil
				}
				if paneDead {
					return "1\n", "", nil
				}
				return "0\n", "", nil
			case "kill-session":
				sessionAlive = false
				return "", "", nil
			default:
				return "", "unexpected subcmd: " + subcmd, errors.New("exit status 1")
			}
		})

		key := ResourceKey{Kind: KindTmux, Key: "job-priv"}
		if _, err := executor.Start(ctx, ExecutionDecl{Command: "id", User: workerUser.Username, Resource: key}); err != nil {
			t.Fatalf("privileged start = %v", err)
		}
		probe, err := executor.Probe(ctx, key)
		if err != nil || probe.State != ProbeAlive {
			t.Fatalf("privileged probe = (%+v, %v), want alive", probe, err)
		}
		frame, err := executor.Capture(ctx, key)
		if err != nil || strings.TrimSpace(string(frame)) != "worker-output" {
			t.Fatalf("privileged capture = (%q, %v), want worker-output", frame, err)
		}
		paneDead = true
		evidence, err := executor.Stop(ctx, key)
		if err != nil || !evidence.Confirmed || evidence.ExitCode != 7 {
			t.Fatalf("privileged stop = (%+v, %v), want confirmed exit 7", evidence, err)
		}
		if len(cmds) == 0 {
			t.Fatal("expected recorded tmux commands, got none")
		}
		for i, cmd := range cmds {
			wantPrefix := []string{"tmux", "-L", "tagent-svc_worker"}
			if len(cmd.Args) < len(wantPrefix) || !reflect.DeepEqual(cmd.Args[:3], wantPrefix) {
				t.Fatalf("cmd[%d].Args = %v, want leading %v", i, cmd.Args, wantPrefix)
			}
			if cmd.SysProcAttr == nil || cmd.SysProcAttr.Credential == nil {
				t.Fatalf("cmd[%d] missing SysProcAttr.Credential", i)
			}
			cred := cmd.SysProcAttr.Credential
			if cred.Uid != 1001 || cred.Gid != 1002 {
				t.Fatalf("cmd[%d] credential = (uid=%d gid=%d), want (1001, 1002)", i, cred.Uid, cred.Gid)
			}
			envMap := map[string]string{}
			for _, kv := range cmd.Env {
				if k, v, ok := strings.Cut(kv, "="); ok {
					envMap[k] = v
				}
			}
			for k, want := range map[string]string{
				"HOME":    workerUser.HomeDir,
				"USER":    workerUser.Username,
				"LOGNAME": workerUser.Username,
				"TMPDIR":  "/tmp",
				"PATH":    "/usr/bin:/bin",
				"TERM":    "xterm-256color",
				"LANG":    "C.UTF-8",
			} {
				if envMap[k] != want {
					t.Fatalf("cmd[%d] env %s = %q, want %q", i, k, envMap[k], want)
				}
			}
			if _, leaked := envMap["TMUX"]; leaked {
				t.Fatalf("cmd[%d] leaked host TMUX env", i)
			}
			if _, leaked := envMap["TMUX_TMPDIR"]; leaked {
				t.Fatalf("cmd[%d] leaked host TMUX_TMPDIR env", i)
			}
		}
	})

	t.Run("non_privileged_uses_sudo_n_and_numeric_uid_lookup", func(t *testing.T) {
		t.Setenv("OPENAI_API_KEY", "secret")
		t.Setenv("TMUX", "/tmp/host-tmux")
		t.Setenv("TMUX_PANE", "%9")
		t.Setenv("TMPDIR", "/tmp/host-private")
		t.Setenv("PATH", "/usr/bin:/bin")
		t.Setenv("TERM", "xterm-256color")
		t.Setenv("LANG", "C.UTF-8")

		var cmds []*osexec.Cmd
		var sessionAlive bool
		var markerLine string
		executor := newMockExecutor("1001", 1000, func(cmd *osexec.Cmd) (string, string, error) {
			cmds = append(cmds, cmd)
			subcmd := cmd.Args[9]
			switch subcmd {
			case "list-sessions":
				if !sessionAlive {
					return "", "no server running on /tmp/tmux-1001/tagent-svc_worker", errors.New("exit status 1")
				}
				return "job-sudo\n", "", nil
			case "new-session":
				sessionAlive = true
				return "", "", nil
			case "set-option":
				return "", "", nil
			case "show-options":
				return "on\n", "", nil
			case "respawn-pane":
				shellLine := cmd.Args[len(cmd.Args)-1]
				if start := strings.Index(shellLine, generationMarkerPrefix); start >= 0 {
					rest := shellLine[start:]
					if end := strings.Index(rest, generationMarkerSuffix); end >= 0 {
						markerLine = rest[:end+len(generationMarkerSuffix)]
					}
				}
				return "", "", nil
			case "capture-pane":
				return markerLine + "\nsudo-ok\n" + markerLine + "\n", "", nil
			default:
				return "", "", nil
			}
		})

		key := ResourceKey{Kind: KindTmux, Key: "job-sudo"}
		if _, err := executor.Start(ctx, ExecutionDecl{Command: "id", User: "1001", Resource: key}); err != nil {
			t.Fatalf("non-privileged start = %v", err)
		}
		if len(cmds) == 0 {
			t.Fatal("expected recorded sudo commands, got none")
		}
		wantPrefix := []string{"sudo", "-n", "-H", "-u", "svc.worker", "--", "tmux", "-L", "tagent-svc_worker"}
		wantEnv := execUserEnv(workerUser)
		for i, cmd := range cmds {
			if len(cmd.Args) < len(wantPrefix) || !reflect.DeepEqual(cmd.Args[:len(wantPrefix)], wantPrefix) {
				t.Fatalf("cmd[%d].Args = %v, want leading %v", i, cmd.Args, wantPrefix)
			}
			if cmd.SysProcAttr != nil {
				t.Fatalf("cmd[%d].SysProcAttr = %+v, want nil for non-privileged sudo path", i, cmd.SysProcAttr)
			}
			if !reflect.DeepEqual(cmd.Env, wantEnv) {
				t.Fatalf("cmd[%d].Env = %v, want %v", i, cmd.Env, wantEnv)
			}
		}
	})

	t.Run("sudo_failure_fails_closed_without_host_fallback", func(t *testing.T) {
		for _, tc := range []struct {
			name   string
			stderr string
			err    error
		}{
			{name: "password_required", stderr: "sudo: a password is required", err: errors.New("exit status 1")},
			{name: "no_new_privileges", stderr: "sudo: The \"no new privileges\" flag is set, which prevents sudo from running as root.", err: errors.New("exit status 1")},
			{name: "sudo_missing_file_not_misread_as_absent_server", stderr: "sudo: /etc/sudoers: No such file or directory", err: errors.New("exit status 1")},
			{name: "sudo_binary_not_found", stderr: "", err: osexec.ErrNotFound},
		} {
			t.Run(tc.name, func(t *testing.T) {
				var calls int
				executor := newMockExecutor(workerUser.Username, 1000, func(cmd *osexec.Cmd) (string, string, error) {
					calls++
					if len(cmd.Args) == 0 || cmd.Args[0] != "sudo" {
						t.Fatalf("unexpected fallback to non-sudo command: %v", cmd.Args)
					}
					return "", tc.stderr, tc.err
				})
				_, err := executor.Start(ctx, ExecutionDecl{
					Command:  "id",
					User:     workerUser.Username,
					Resource: ResourceKey{Kind: KindTmux, Key: "job-denied"},
				})
				if !errors.Is(err, ErrExecUserUnavailable) {
					t.Fatalf("start error = %v, want ErrExecUserUnavailable", err)
				}
				if calls != 1 {
					t.Fatalf("command invocations = %d, want 1 with zero fallback", calls)
				}
			})
		}
	})
}

func TestTmuxExecutorSudoSanitizesEnvironment(t *testing.T) {
	target := &osuser.User{Uid: "1001", Gid: "1002", Username: "svc.worker", HomeDir: "/home/svc.worker"}
	executor := &TmuxExecutor{geteuid: func() int { return 1000 }}

	t.Run("sanitizes_host_secrets_and_tmux_vars", func(t *testing.T) {
		t.Setenv("OPENAI_API_KEY", "secret")
		t.Setenv("ANTHROPIC_API_KEY", "sk-ant-secret")
		t.Setenv("TMUX", "/tmp/host-tmux")
		t.Setenv("TMUX_PANE", "%9")
		t.Setenv("TMUX_TMPDIR", "/tmp/host-private")
		t.Setenv("TMPDIR", "/tmp/host-private-tmp")
		t.Setenv("PATH", "/usr/bin:/bin")
		t.Setenv("TERM", "xterm-256color")
		t.Setenv("LANG", "C.UTF-8")

		cmd, usedSudo, err := executor.prepareTmuxCommand(context.Background(), target, []string{"list-sessions"})
		if err != nil {
			t.Fatalf("prepareTmuxCommand() error = %v", err)
		}
		if !usedSudo {
			t.Fatal("prepareTmuxCommand() usedSudo = false, want true for non-zero euid")
		}
		wantArgs := []string{"sudo", "-n", "-H", "-u", target.Username, "--", "tmux", "-L", "tagent-svc_worker", "list-sessions"}
		if !reflect.DeepEqual(cmd.Args, wantArgs) {
			t.Fatalf("cmd.Args = %v, want %v", cmd.Args, wantArgs)
		}
		if cmd.Env == nil {
			t.Fatal("cmd.Env = nil, want explicit sanitized environment")
		}
		if wantEnv := execUserEnv(target); !reflect.DeepEqual(cmd.Env, wantEnv) {
			t.Fatalf("cmd.Env = %v, want %v", cmd.Env, wantEnv)
		}

		envMap := make(map[string]string, len(cmd.Env))
		for _, kv := range cmd.Env {
			k, v, ok := strings.Cut(kv, "=")
			if !ok {
				t.Fatalf("malformed env entry %q", kv)
			}
			if _, dup := envMap[k]; dup {
				t.Fatalf("duplicate env key %q in %v", k, cmd.Env)
			}
			envMap[k] = v
		}

		wantMap := map[string]string{
			"HOME":    target.HomeDir,
			"USER":    target.Username,
			"LOGNAME": target.Username,
			"TMPDIR":  "/tmp",
			"PATH":    "/usr/bin:/bin",
			"TERM":    "xterm-256color",
			"LANG":    "C.UTF-8",
		}
		if !reflect.DeepEqual(envMap, wantMap) {
			t.Fatalf("sanitized env map = %v, want %v", envMap, wantMap)
		}

		for _, forbiddenKey := range []string{"OPENAI_API_KEY", "ANTHROPIC_API_KEY", "TMUX", "TMUX_PANE", "TMUX_TMPDIR"} {
			if _, leaked := envMap[forbiddenKey]; leaked {
				t.Fatalf("sudo cmd.Env leaked %s", forbiddenKey)
			}
		}
		joined := strings.Join(cmd.Env, "\n")
		for _, forbiddenVal := range []string{"secret", "sk-ant-secret", "/tmp/host-tmux", "%9", "/tmp/host-private"} {
			if strings.Contains(joined, forbiddenVal) {
				t.Fatalf("sudo cmd.Env leaked host value %q in %v", forbiddenVal, cmd.Env)
			}
		}
	})

	t.Run("omits_empty_optional_vars_without_leaking_secrets", func(t *testing.T) {
		t.Setenv("OPENAI_API_KEY", "secret")
		t.Setenv("TMUX", "/tmp/host-tmux")
		t.Setenv("TMUX_PANE", "%9")
		t.Setenv("TMPDIR", "/tmp/host-private")
		t.Setenv("PATH", "")
		t.Setenv("TERM", "")
		t.Setenv("LANG", "")

		cmd, usedSudo, err := executor.prepareTmuxCommand(context.Background(), target, []string{"list-sessions"})
		if err != nil || !usedSudo {
			t.Fatalf("prepareTmuxCommand() = (usedSudo=%v, err=%v), want (true, nil)", usedSudo, err)
		}
		wantEnv := []string{
			"HOME=" + target.HomeDir,
			"USER=" + target.Username,
			"LOGNAME=" + target.Username,
			"TMPDIR=/tmp",
		}
		if !reflect.DeepEqual(cmd.Env, wantEnv) {
			t.Fatalf("cmd.Env = %v, want %v", cmd.Env, wantEnv)
		}
	})
}
