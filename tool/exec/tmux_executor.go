// The executor face of the tmux mechanism: the TmuxExecutor type, the tmux
// client call, the first-frame observation, and the four Executor methods.
// The session reads live in tmux_session.go, and the command line beside the
// exit record in tmux_command.go.
package exec

import (
	"bytes"
	"context"
	"crypto/rand"
	"encoding/hex"
	"errors"
	"fmt"
	"os"
	osexec "os/exec"
	osuser "os/user"
	"strconv"
	"strings"
	"sync"
	"syscall"
	"time"
)

// TmuxExecutor is the Executor over real tmux sessions: every resource key names
// one tmux session, the command of a declaration runs inside that session, and
// the pane is kept after its command exits so the recorded output and exit
// status stay observable until the resource is stopped.
type TmuxExecutor struct {
	startWindow   time.Duration
	pollInterval  time.Duration
	commandWindow time.Duration
	// user is the operating-system account this executor isolates its tmux
	// sessions under; empty binds the host process's effective user.
	user string
	// currentUser, lookupUser, lookupUserID, geteuid and runCmd default to
	// os/user, os.Geteuid and Cmd.Run so account resolution and command
	// construction are verifiable in unit tests without root privileges.
	currentUser  func() (*osuser.User, error)
	lookupUser   func(string) (*osuser.User, error)
	lookupUserID func(string) (*osuser.User, error)
	geteuid      func() int
	runCmd       func(cmd *osexec.Cmd) (stdout, stderr string, err error)
	// mu guards gens: the generation one key ran under, consulted by Capture,
	// Stop and the receipt's execution proof.
	mu sync.Mutex
	// gens keeps the generation of every key this executor started, so a captured
	// frame is verified against the token the current session was minted under.
	gens map[ResourceKey]tmuxGeneration
}

const (
	// tmuxStartWindow bounds the observation Start waits for a first frame.
	tmuxStartWindow = 300 * time.Millisecond
	// tmuxPollInterval is the observation cadence of the Start window.
	tmuxPollInterval = 10 * time.Millisecond
	// tmuxCommandWindow bounds one tmux client invocation.
	tmuxCommandWindow = 5 * time.Second
	// tmuxSessionMaxName is the longest session name one key may name.
	tmuxSessionMaxName = 64
	// tmuxServerAttempts and tmuxServerRetryGap bound the re-reads of a session
	// list whose client reports no server: a busy server refuses a client
	// transiently, and one refusal is no evidence that the sessions left.
	tmuxServerAttempts = 5
	tmuxServerRetryGap = 20 * time.Millisecond
	// tmuxStopRecheckGap is the pause before a stop re-reads a session list that
	// did not name the resource, so a live session is never killed on one
	// transient read.
	tmuxStopRecheckGap = 20 * time.Millisecond
	// tmuxDrainWindow is how long a command's pane stays open after the command
	// exits, so the pane's screen records the output of a command that ends at
	// once even beside concurrent clients.
	tmuxDrainWindow = 100 * time.Millisecond
	// tmuxExitRecordDir names the directory below the user's cache directory
	// that keeps one session's recorded exit status.
	tmuxExitRecordDir = "exec-exit"
)

var (
	// ErrExecUserUnavailable reports an execution whose declared
	// operating-system account does not exist, does not match the executor's
	// bound account, or cannot be switched to without interactive credentials.
	ErrExecUserUnavailable = errors.New("exec: the declared operating-system user cannot be switched to")
	// errSessionNameInvalid reports a resource key that is not a usable session name.
	errSessionNameInvalid = errors.New("exec: the resource key is not a usable tmux session name")
	// errSessionExists reports a key whose session is already running.
	errSessionExists = errors.New("exec: the tmux session is already running under that key")
	// errCommandMissing reports a declaration that names no command.
	errCommandMissing = errors.New("exec: the declaration names no command")
)

// NewDeferredTmuxExecutor returns the executor port over the tmux sessions of
// this system, resolved on the first call instead of at construction. A process
// that mounts the execution consumer before any declaration grants the exec face
// builds nothing here until a call of that face needs the sessions, and a system
// without tmux is refused by name at that call, never read as a working executor
// that fails later.
func NewDeferredTmuxExecutor() Executor {
	return NewDeferredTmuxExecutorForUser("")
}

// NewDeferredTmuxExecutorForUser returns the executor port over the tmux
// sessions of the declared operating-system account, resolved on the first call.
// An empty user binds the host process's effective user.
func NewDeferredTmuxExecutorForUser(user string) Executor {
	return &deferredExecutor{user: strings.TrimSpace(user)}
}

// deferredExecutor defers the tmux executor construction to the first call. The
// manager in front of it refuses a call whose system capability is missing
// before any method here runs, so a deferred resolution never turns a capability
// refusal into a construction error.
type deferredExecutor struct {
	mu      sync.Mutex
	user    string
	backend Executor
}

// resolve reports the tmux executor, building it on the first call.
func (e *deferredExecutor) resolve() (Executor, error) {
	e.mu.Lock()
	defer e.mu.Unlock()
	if e.backend != nil {
		return e.backend, nil
	}
	built, err := newTmuxExecutor(IsTmuxAvailable, e.user)
	if err != nil {
		return nil, err
	}
	e.backend = built
	return built, nil
}

// Start begins one external execution through the resolved executor.
func (e *deferredExecutor) Start(ctx context.Context, decl ExecutionDecl) (ResourceKey, error) {
	backend, err := e.resolve()
	if err != nil {
		return ResourceKey{}, err
	}
	return backend.Start(ctx, decl)
}

// Probe reports the state one probe observed through the resolved executor.
func (e *deferredExecutor) Probe(ctx context.Context, key ResourceKey) (ProbeResult, error) {
	backend, err := e.resolve()
	if err != nil {
		return ProbeResult{}, err
	}
	return backend.Probe(ctx, key)
}

// Capture reports the output recorded through the resolved executor.
func (e *deferredExecutor) Capture(ctx context.Context, key ResourceKey) ([]byte, error) {
	backend, err := e.resolve()
	if err != nil {
		return nil, err
	}
	return backend.Capture(ctx, key)
}

// Stop asks the resolved executor to terminate one execution.
func (e *deferredExecutor) Stop(ctx context.Context, key ResourceKey) (StopEvidence, error) {
	backend, err := e.resolve()
	if err != nil {
		return StopEvidence{}, err
	}
	return backend.Stop(ctx, key)
}

// newTmuxExecutor returns the executor beside the given availability probe and
// optional operating-system account.
func newTmuxExecutor(probe func() bool, user string) (*TmuxExecutor, error) {
	if probe == nil || !probe() {
		return nil, ErrTmuxUnavailable
	}
	return &TmuxExecutor{
		startWindow:   tmuxStartWindow,
		pollInterval:  tmuxPollInterval,
		commandWindow: tmuxCommandWindow,
		user:          strings.TrimSpace(user),
		gens:          map[ResourceKey]tmuxGeneration{},
	}, nil
}

// Start creates the session the declaration's resource key names and runs its
// command inside it, with the pane kept after the command exits. The session
// opens on its own shell, the exit-retaining option is applied there, and the
// pane is then respawned with the declared command: the command starts only
// after the window is certain to keep its pane, so an exit status stays
// observable even for a command that ends at once and even beside a busy
// server. The option is read back before the command starts, so a window that
// did not take it fails the start instead of losing the ending later. The
// command runs in a subshell whose status is re-raised after a drain window, so
// a command that ends at once still leaves its output on the pane, and the status
// is also written to the session's exit record when running as the host user, so
// an ending tmux did not keep still answers the status the command ended with.
// Every start mints a random generation token, binds the exit record to it and
// makes the wrapper write a marker line of that token before and after the
// command; a captured frame is only answered as this generation's output once
// that marker was observed.
func (e *TmuxExecutor) Start(ctx context.Context, decl ExecutionDecl) (ResourceKey, error) {
	name, err := sessionNameOf(decl.Resource)
	if err != nil {
		return ResourceKey{}, err
	}
	if strings.TrimSpace(decl.Command) == "" {
		return ResourceKey{}, errCommandMissing
	}
	target, err := e.resolveTargetForDecl(decl.User)
	if err != nil {
		return ResourceKey{}, err
	}
	crossAccount := target != nil
	exists, err := e.sessionExists(ctx, target, name)
	if err != nil {
		return ResourceKey{}, err
	}
	if exists {
		return ResourceKey{}, fmt.Errorf("%w: %s", errSessionExists, name)
	}
	token, err := mintGenerationToken()
	if err != nil {
		return ResourceKey{}, err
	}
	record := newExitRecordForUser(name, token, crossAccount)
	e.setGeneration(decl.Resource, tmuxGeneration{token: token, target: target})
	started := false
	defer func() {
		if started {
			return
		}
		e.forgetGeneration(decl.Resource)
		if !crossAccount {
			clearExitRecord(name)
		}
	}()
	args := []string{"new-session", "-d", "-s", name}
	if decl.Dir != "" {
		args = append(args, "-c", decl.Dir)
	}
	if _, startErr := e.tmuxFor(ctx, target, args...); startErr != nil {
		if errors.Is(startErr, ErrExecUserUnavailable) {
			return ResourceKey{}, startErr
		}
		created, probeErr := e.sessionExists(ctx, target, name)
		if probeErr != nil || !created {
			return ResourceKey{}, startErr
		}
	}
	if _, err := e.tmuxFor(ctx, target, "set-option", "-w", "-t", name, "remain-on-exit", "on"); err != nil {
		_, _ = e.tmuxFor(ctx, target, "kill-session", "-t", name)
		return ResourceKey{}, err
	}
	kept, err := e.tmuxFor(ctx, target, "show-options", "-w", "-v", "-t", name, "remain-on-exit")
	if err != nil {
		_, _ = e.tmuxFor(ctx, target, "kill-session", "-t", name)
		return ResourceKey{}, err
	}
	if setting := strings.TrimSpace(kept); setting != "on" {
		_, _ = e.tmuxFor(ctx, target, "kill-session", "-t", name)
		return ResourceKey{}, fmt.Errorf("exec: the tmux window of %s kept remain-on-exit %q, want on", name, setting)
	}
	respawn := []string{"respawn-pane", "-k", "-t", name}
	if decl.Dir != "" {
		respawn = append(respawn, "-c", decl.Dir)
	}
	respawn = append(respawn, commandLineWithDrain(decl, record, token))
	if _, err := e.tmuxFor(ctx, target, respawn...); err != nil {
		_, _ = e.tmuxFor(ctx, target, "kill-session", "-t", name)
		return ResourceKey{}, err
	}
	e.awaitFirstFrame(ctx, decl.Resource)
	started = true
	return decl.Resource, nil
}

// Probe reports the state one probe observed for key: a key absent from the
// session list is dead, a key whose pane ended is dead, and a probe that could
// not read the session list or the pane reports unknown rather than death.
func (e *TmuxExecutor) Probe(ctx context.Context, key ResourceKey) (ProbeResult, error) {
	name, err := sessionNameOf(key)
	if err != nil {
		return ProbeResult{}, err
	}
	target, err := e.resolveTargetForKey(key)
	if err != nil {
		return ProbeResult{}, err
	}
	names, err := e.sessionNames(ctx, target)
	if err != nil {
		if errors.Is(err, ErrExecUserUnavailable) {
			return ProbeResult{}, err
		}
		return ProbeResult{State: ProbeUnknown, Detail: err.Error()}, nil
	}
	if !containsName(names, name) {
		return ProbeResult{State: ProbeDead, Detail: "the session is absent from the tmux session list"}, nil
	}
	paneDead, err := e.tmuxFor(ctx, target, "display-message", "-p", "-t", name, "#{pane_dead}")
	if err != nil {
		if errors.Is(err, ErrExecUserUnavailable) {
			return ProbeResult{}, err
		}
		return ProbeResult{State: ProbeUnknown, Detail: err.Error()}, nil
	}
	if strings.TrimSpace(paneDead) == "1" {
		return ProbeResult{State: ProbeDead, Detail: "the pane behind the session is dead"}, nil
	}
	return ProbeResult{State: ProbeAlive}, nil
}

// Capture returns the frame tmux records for key: the pane's history and its
// visible rows, read as one frame so a later read never replaces the output an
// earlier read observed. The frame is verified against the token of the
// generation this executor started for the key: a frame that does not carry the
// marker before the generation was ever proven is another generation's
// scrollback and is refused by name. The generation markers are stripped before
// the frame is answered, so the marker never reaches user-visible output.
func (e *TmuxExecutor) Capture(ctx context.Context, key ResourceKey) ([]byte, error) {
	frame, err := e.captureRaw(ctx, key)
	if err != nil {
		return nil, err
	}
	generation, known := e.generationOf(key)
	if !known || generation.proven {
		return stripGenerationMarkers(frame), nil
	}
	if !e.noteGenerationProof(key, frame) {
		return nil, fmt.Errorf("%w: %s", errStaleGeneration, key)
	}
	return stripGenerationMarkers(frame), nil
}

// captureRaw reads the frame tmux records for key without judging the
// generation it belongs to: the start window and Capture build their verdicts
// on it.
func (e *TmuxExecutor) captureRaw(ctx context.Context, key ResourceKey) ([]byte, error) {
	name, err := sessionNameOf(key)
	if err != nil {
		return nil, err
	}
	target, err := e.resolveTargetForKey(key)
	if err != nil {
		return nil, err
	}
	out, err := e.tmuxFor(ctx, target, "capture-pane", "-p", "-S", "-", "-t", name)
	if err != nil {
		return nil, err
	}
	return []byte(out), nil
}

// Stop ends the session behind key and reports what was observed: a pane that
// already ended answers its recorded exit status, a dead pane whose tmux kept no
// status answers the status the session's own record kept, a live pane is killed
// and the stop is confirmed by the session leaving the list, and an exit status
// neither the pane nor its record carried is reported as -1 rather than as a
// clean exit. A session list that does not name the key is read again before the
// ending is confirmed, because a client refused by a busy server reads no
// sessions at all, and a server that left mid-read took every session with it;
// the pane state beside its status is read in one message, and the record is
// removed as it is read, so no status is kept beside a session that left. The
// fallback record is bound to the generation this executor started: a record a
// different generation wrote is never used as this session's exit status.
func (e *TmuxExecutor) Stop(ctx context.Context, key ResourceKey) (StopEvidence, error) {
	name, err := sessionNameOf(key)
	if err != nil {
		return StopEvidence{Resource: key}, err
	}
	evidence := StopEvidence{Resource: key, ExitCode: -1}
	target, err := e.resolveTargetForKey(key)
	if err != nil {
		evidence.Reason = err.Error()
		return evidence, err
	}
	crossAccount := target != nil
	generation, hasGeneration := e.generationOf(key)
	names, err := e.sessionNames(ctx, target)
	if err != nil {
		evidence.Reason = err.Error()
		return evidence, err
	}
	if !containsName(names, name) {
		if !sleepContext(ctx, tmuxStopRecheckGap) {
			if !crossAccount {
				clearExitRecord(name)
			}
			e.forgetGeneration(key)
			evidence.Confirmed = true
			return evidence, nil
		}
		again, againErr := e.sessionNames(ctx, target)
		if againErr != nil {
			evidence.Reason = againErr.Error()
			return evidence, againErr
		}
		if !containsName(again, name) {
			if !crossAccount {
				clearExitRecord(name)
			}
			e.forgetGeneration(key)
			evidence.Confirmed = true
			return evidence, nil
		}
	}
	paneDeath, deadErr := e.tmuxFor(ctx, target, "display-message", "-p", "-t", name, "#{pane_dead} #{pane_dead_status}")
	if deadErr == nil {
		fields := strings.Fields(paneDeath)
		if len(fields) > 0 && fields[0] == "1" {
			recorded := -1
			if hasGeneration && !crossAccount {
				recorded = takeRecordedExitStatus(name, generation.token)
			}
			status := ""
			if len(fields) > 1 {
				status = fields[1]
			}
			if code, convErr := strconv.Atoi(status); convErr == nil {
				evidence.ExitCode = code
			} else {
				evidence.ExitCode = recorded
			}
		}
	}
	if _, killErr := e.tmuxFor(ctx, target, "kill-session", "-t", name); killErr != nil {
		if errors.Is(killErr, ErrExecUserUnavailable) {
			evidence.Reason = killErr.Error()
			return evidence, killErr
		}
		absent, probeErr := e.sessionAbsent(ctx, target, name)
		if probeErr == nil && absent {
			if !crossAccount {
				clearExitRecord(name)
			}
			e.forgetGeneration(key)
			evidence.Confirmed = true
			return evidence, nil
		}
		if probeErr != nil {
			evidence.Reason = probeErr.Error()
		} else {
			evidence.Reason = killErr.Error()
		}
		return evidence, killErr
	}
	absent, err := e.sessionAbsent(ctx, target, name)
	if err != nil {
		evidence.Reason = err.Error()
		return evidence, err
	}
	if !absent {
		evidence.Reason = "the session survived the stop request"
		return evidence, nil
	}
	if !crossAccount {
		clearExitRecord(name)
	}
	e.forgetGeneration(key)
	evidence.Confirmed = true
	return evidence, nil
}

// awaitFirstFrame observes the new session until its recorded frame carries
// content or the Start window closes. A frame that carries the generation
// marker proves the generation there, so the first verified read of the session
// is already the answer's evidence; a frame without the marker keeps the window
// open, because the generation is not proven yet.
func (e *TmuxExecutor) awaitFirstFrame(ctx context.Context, key ResourceKey) {
	window := e.startWindow
	if window <= 0 {
		window = tmuxStartWindow
	}
	cadence := e.pollInterval
	if cadence <= 0 {
		cadence = tmuxPollInterval
	}
	deadline := time.Now().Add(window)
	for {
		if frame, err := e.captureRaw(ctx, key); err == nil && len(bytes.TrimSpace(frame)) > 0 {
			if e.noteGenerationProof(key, frame) {
				return
			}
		}
		if !time.Now().Before(deadline) || ctx.Err() != nil {
			return
		}
		if !sleepContext(ctx, cadence) {
			return
		}
	}
}

// tmuxFor runs one tmux client invocation for target under the command window
// and reports its standard output beside the diagnostic of a failed call. When
// target is non-nil, the call targets the account's dedicated tmux socket and
// drops credentials or switches via non-interactive sudo without falling back.
func (e *TmuxExecutor) tmuxFor(ctx context.Context, target *osuser.User, args ...string) (string, error) {
	window := e.commandWindow
	if window <= 0 {
		window = tmuxCommandWindow
	}
	callCtx, cancel := context.WithTimeout(ctx, window)
	defer cancel()
	cmd, usedSudo, err := e.prepareTmuxCommand(callCtx, target, args)
	if err != nil {
		return "", err
	}
	var stdout, stderr string
	if e.runCmd != nil {
		stdout, stderr, err = e.runCmd(cmd)
	} else {
		var outBuf, errBuf bytes.Buffer
		cmd.Stdout = &outBuf
		cmd.Stderr = &errBuf
		err = cmd.Run()
		stdout = outBuf.String()
		stderr = errBuf.String()
	}
	if err != nil {
		subcmd := ""
		if len(args) > 0 {
			subcmd = args[0]
		}
		detail := strings.TrimSpace(stderr)
		if usedSudo && isSudoSwitchFailure(err, detail) {
			if detail == "" {
				return stdout, fmt.Errorf("%w: tmux %s as %q: %v", ErrExecUserUnavailable, subcmd, target.Username, err)
			}
			return stdout, fmt.Errorf("%w: tmux %s as %q: %v: %s", ErrExecUserUnavailable, subcmd, target.Username, err, detail)
		}
		if target != nil && !usedSudo && (errors.Is(err, syscall.EPERM) || errors.Is(err, syscall.EACCES)) {
			if detail == "" {
				return stdout, fmt.Errorf("%w: tmux %s as %q: %v", ErrExecUserUnavailable, subcmd, target.Username, err)
			}
			return stdout, fmt.Errorf("%w: tmux %s as %q: %v: %s", ErrExecUserUnavailable, subcmd, target.Username, err, detail)
		}
		if detail == "" {
			return stdout, fmt.Errorf("exec: tmux %s: %w", subcmd, err)
		}
		return stdout, fmt.Errorf("exec: tmux %s: %w: %s", subcmd, err, detail)
	}
	return stdout, nil
}

// resolveTargetForDecl resolves the effective target operating-system account
// for Start, refusing a declaration user that conflicts with the executor's
// bound account.
func (e *TmuxExecutor) resolveTargetForDecl(declUser string) (*osuser.User, error) {
	bound := strings.TrimSpace(e.user)
	requested := strings.TrimSpace(declUser)
	if bound != "" && requested != "" && requested != bound {
		return nil, fmt.Errorf("%w: declaration user %q does not match executor user %q", ErrExecUserUnavailable, requested, bound)
	}
	target := bound
	if target == "" {
		target = requested
	}
	return e.resolveExecTarget(target)
}

// IsCrossAccountUser reports whether user names an operating-system account
// distinct from the host process's effective user. An empty user or an account
// matching the effective user or UID returns false; any other non-empty
// declaration (including an unknown or invalid account name) returns true so
// assembly fails closed before granting in-process host-account tools.
func IsCrossAccountUser(user string) bool {
	trimmed := strings.TrimSpace(user)
	if trimmed == "" {
		return false
	}
	euid := strconv.Itoa(os.Geteuid())
	if trimmed == euid {
		return false
	}
	target, err := (&TmuxExecutor{}).resolveExecTarget(trimmed)
	if err != nil {
		return true
	}
	return target != nil
}

// resolveTargetForKey resolves the effective target operating-system account
// for Probe, Capture and Stop over key.
func (e *TmuxExecutor) resolveTargetForKey(key ResourceKey) (*osuser.User, error) {
	if generation, ok := e.generationOf(key); ok && generation.target != nil {
		return generation.target, nil
	}
	return e.resolveExecTarget(strings.TrimSpace(e.user))
}

// resolveExecTarget validates and resolves name to a cross-account *os/user.User.
// An empty name or an account matching the host process's effective user returns
// (nil, nil) so the call stays on the direct host-user path.
func (e *TmuxExecutor) resolveExecTarget(name string) (*osuser.User, error) {
	if name == "" {
		return nil, nil
	}
	if !validExecUserName(name) {
		return nil, fmt.Errorf("%w: invalid user name %q", ErrExecUserUnavailable, name)
	}
	currentFn := e.currentUser
	if currentFn == nil {
		currentFn = osuser.Current
	}
	cur, curErr := currentFn()
	if curErr == nil && cur != nil && (name == cur.Username || name == cur.Uid) {
		return nil, nil
	}
	lookupFn := e.lookupUser
	if lookupFn == nil {
		lookupFn = osuser.Lookup
	}
	lookupIDFn := e.lookupUserID
	if lookupIDFn == nil {
		lookupIDFn = osuser.LookupId
	}
	var (
		u       *osuser.User
		lookErr error
	)
	if isAllDigits(name) {
		u, lookErr = lookupIDFn(name)
		if lookErr != nil {
			u, lookErr = lookupFn(name)
		}
	} else {
		u, lookErr = lookupFn(name)
	}
	if lookErr != nil || u == nil {
		return nil, fmt.Errorf("%w: %q: %v", ErrExecUserUnavailable, name, lookErr)
	}
	if curErr == nil && cur != nil && (u.Username == cur.Username || u.Uid == cur.Uid) {
		return nil, nil
	}
	return u, nil
}

// prepareTmuxCommand builds the os/exec.Cmd for one tmux invocation. A nil
// target runs tmux directly under the host process's effective user; a non-nil
// target binds an account-scoped socket and either drops kernel credentials
// when effective UID is 0 or runs non-interactive sudo otherwise.
func (e *TmuxExecutor) prepareTmuxCommand(ctx context.Context, target *osuser.User, args []string) (*osexec.Cmd, bool, error) {
	if target == nil {
		return osexec.CommandContext(ctx, "tmux", args...), false, nil
	}
	fullArgs := append([]string{"-L", tmuxSocketNameForUser(target.Username)}, args...)
	euidFn := e.geteuid
	if euidFn == nil {
		euidFn = os.Geteuid
	}
	if euidFn() == 0 {
		uid, err := strconv.ParseUint(target.Uid, 10, 32)
		if err != nil {
			return nil, false, fmt.Errorf("%w: parse uid %q for %q: %v", ErrExecUserUnavailable, target.Uid, target.Username, err)
		}
		gid, err := strconv.ParseUint(target.Gid, 10, 32)
		if err != nil {
			return nil, false, fmt.Errorf("%w: parse gid %q for %q: %v", ErrExecUserUnavailable, target.Gid, target.Username, err)
		}
		var groups []uint32
		if rawGroups, grpErr := target.GroupIds(); grpErr == nil {
			for _, raw := range rawGroups {
				if parsed, parseErr := strconv.ParseUint(raw, 10, 32); parseErr == nil {
					groups = append(groups, uint32(parsed))
				}
			}
		} else {
			groups = []uint32{uint32(gid)}
		}
		cmd := osexec.CommandContext(ctx, "tmux", fullArgs...)
		cmd.SysProcAttr = &syscall.SysProcAttr{
			Credential: &syscall.Credential{
				Uid:    uint32(uid),
				Gid:    uint32(gid),
				Groups: groups,
			},
		}
		cmd.Env = execUserEnv(target)
		return cmd, false, nil
	}
	sudoArgs := append([]string{"-n", "-H", "-u", target.Username, "--", "tmux"}, fullArgs...)
	cmd := osexec.CommandContext(ctx, "sudo", sudoArgs...)
	cmd.Env = execUserEnv(target)
	return cmd, true, nil
}

// execUserEnv builds the clean environment handed to a cross-account tmux
// invocation for u without inheriting host secrets or host-private tmux variables.
func execUserEnv(u *osuser.User) []string {
	env := []string{
		"HOME=" + u.HomeDir,
		"USER=" + u.Username,
		"LOGNAME=" + u.Username,
		"TMPDIR=/tmp",
	}
	for _, key := range []string{"PATH", "TERM", "LANG"} {
		if value := os.Getenv(key); value != "" {
			env = append(env, key+"="+value)
		}
	}
	return env
}

// validExecUserName reports whether name carries only characters safe for an
// operating-system account name passed to lookup and non-interactive switching.
func validExecUserName(name string) bool {
	if name == "" || strings.HasPrefix(name, "-") {
		return false
	}
	body := name
	if strings.HasSuffix(body, "$") {
		body = body[:len(body)-1]
		if body == "" {
			return false
		}
	}
	for _, r := range body {
		switch {
		case r >= 'a' && r <= 'z':
		case r >= 'A' && r <= 'Z':
		case r >= '0' && r <= '9':
		case r == '_', r == '.', r == '-':
		default:
			return false
		}
	}
	return true
}

// isAllDigits reports whether value is a non-empty ASCII decimal string.
func isAllDigits(value string) bool {
	if value == "" {
		return false
	}
	for _, r := range value {
		if r < '0' || r > '9' {
			return false
		}
	}
	return true
}

// tmuxSocketNameForUser derives the isolated tmux socket name bound to username.
func tmuxSocketNameForUser(username string) string {
	return "tagent-" + sanitizeSocketToken(username)
}

// sanitizeSocketToken maps username to a safe single-segment tmux socket token.
func sanitizeSocketToken(username string) string {
	var b strings.Builder
	b.Grow(len(username))
	for _, r := range username {
		switch {
		case r >= 'a' && r <= 'z':
			b.WriteRune(r)
		case r >= 'A' && r <= 'Z':
			b.WriteRune(r)
		case r >= '0' && r <= '9':
			b.WriteRune(r)
		case r == '-', r == '_':
			b.WriteRune(r)
		default:
			b.WriteByte('_')
		}
	}
	if b.Len() == 0 {
		return "user"
	}
	return b.String()
}

// isSudoSwitchFailure reports whether err and stderr indicate that sudo -n
// could not switch to the target account rather than tmux itself failing.
func isSudoSwitchFailure(err error, stderr string) bool {
	if errors.Is(err, osexec.ErrNotFound) {
		return true
	}
	lower := strings.ToLower(stderr)
	for _, token := range []string{
		"sudo:",
		"a password is required",
		"a terminal is required",
		"not in the sudoers",
		"not allowed to execute",
		"no new privileges",
		"effective uid is not 0",
		"unable to execute",
	} {
		if strings.Contains(lower, token) {
			return true
		}
	}
	return false
}

// containsName reports whether names carries the given name.
func containsName(names []string, name string) bool {
	for _, listed := range names {
		if listed == name {
			return true
		}
	}
	return false
}

// tmuxServerAbsent reports whether err is a tmux verdict that the server is not
// there: a server that never started, a socket that is already gone, and a
// server that left while the client waited all leave every session of it
// absent, and each is told apart from a call that failed beside a live server.
func tmuxServerAbsent(err error) bool {
	if err == nil || errors.Is(err, ErrExecUserUnavailable) {
		return false
	}
	detail := err.Error()
	return strings.Contains(detail, "no server running") ||
		strings.Contains(detail, "No such file or directory") ||
		strings.Contains(detail, "server exited unexpectedly") ||
		strings.Contains(detail, "lost server")
}

// sleepContext waits for one cadence and reports whether the wait finished
// before the context ended.
func sleepContext(ctx context.Context, cadence time.Duration) bool {
	timer := time.NewTimer(cadence)
	defer timer.Stop()
	select {
	case <-ctx.Done():
		return false
	case <-timer.C:
		return true
	}
}

// generationMarkerPrefix and generationMarkerSuffix frame the one dedicated
// marker line a session generation's wrapper writes around its command,
// generationTokenBytes is the entropy of one generation token, and the reads
// verify a captured frame belongs to that generation.
const (
	// generationMarkerPrefix and generationMarkerSuffix frame the one dedicated
	// line a generation's wrapper writes before and after its command, so the
	// marker is told apart from command output by shape alone and stripped whole.
	generationMarkerPrefix = "<<<exec-generation:"
	generationMarkerSuffix = ">>>"
	// generationTokenBytes is the entropy of one generation token.
	generationTokenBytes = 8
)

var (
	// errStaleGeneration reports a captured frame that does not carry the token
	// of the generation this executor started.
	errStaleGeneration = errors.New("exec: the captured frame does not carry the current generation marker")
	// errGenerationToken reports a generation token the system could not mint.
	errGenerationToken = errors.New("exec: the generation token cannot be minted")
)

// tmuxGeneration is the generation one started session runs under: the token its
// marker lines carry, whether a captured frame has already proven the token
// present, and the resolved cross-account user if the session switched accounts.
type tmuxGeneration struct {
	token  string
	proven bool
	target *osuser.User
}

// generationTracker is the optional executor face that keeps one generation per
// held resource.
type generationTracker interface {
	proofOf(ResourceKey) (string, bool)
}

// setGeneration records the generation a key now runs under, replacing whatever
// generation the key carried before.
func (e *TmuxExecutor) setGeneration(key ResourceKey, generation tmuxGeneration) {
	e.mu.Lock()
	defer e.mu.Unlock()
	if e.gens == nil {
		e.gens = map[ResourceKey]tmuxGeneration{}
	}
	e.gens[key] = generation
}

// generationOf reports the generation a key runs under.
func (e *TmuxExecutor) generationOf(key ResourceKey) (tmuxGeneration, bool) {
	e.mu.Lock()
	defer e.mu.Unlock()
	generation, ok := e.gens[key]
	return generation, ok
}

// forgetGeneration drops the generation a key ran under.
func (e *TmuxExecutor) forgetGeneration(key ResourceKey) {
	e.mu.Lock()
	defer e.mu.Unlock()
	delete(e.gens, key)
}

// noteGenerationProof marks the generation of key proven when frame carries its
// token, and reports whether the generation stands proven afterwards.
func (e *TmuxExecutor) noteGenerationProof(key ResourceKey, frame []byte) bool {
	e.mu.Lock()
	defer e.mu.Unlock()
	generation, ok := e.gens[key]
	if !ok || generation.proven {
		return true
	}
	if !frameCarriesGeneration(frame, generation.token) {
		return false
	}
	generation.proven = true
	e.gens[key] = generation
	return true
}

// proofOf reports the execution proof one key's receipt may carry: the
// generation token was verified in a captured frame.
func (e *TmuxExecutor) proofOf(key ResourceKey) (string, bool) {
	generation, ok := e.generationOf(key)
	if !ok || !generation.proven {
		return "", false
	}
	return "generation verified", true
}

// mintGenerationToken mints the random token one session generation is bound to.
func mintGenerationToken() (string, error) {
	raw := make([]byte, generationTokenBytes)
	if _, err := rand.Read(raw); err != nil {
		return "", fmt.Errorf("%w: %v", errGenerationToken, err)
	}
	return hex.EncodeToString(raw), nil
}

// generationMarker renders the dedicated line one generation's wrapper writes.
func generationMarker(token string) string {
	return generationMarkerPrefix + token + generationMarkerSuffix
}

// frameCarriesGeneration reports whether frame carries one complete marker line
// of the given token.
func frameCarriesGeneration(frame []byte, token string) bool {
	if token == "" {
		return false
	}
	want := generationMarker(token)
	for _, line := range strings.Split(strings.ReplaceAll(string(frame), "\r\n", "\n"), "\n") {
		if strings.TrimSuffix(line, "\r") == want {
			return true
		}
	}
	return false
}

// stripGenerationMarkers removes every generation marker line from a frame.
func stripGenerationMarkers(frame []byte) []byte {
	lines := strings.SplitAfter(string(frame), "\n")
	var clean strings.Builder
	clean.Grow(len(frame))
	for _, line := range lines {
		body := strings.TrimSuffix(line, "\n")
		body = strings.TrimSuffix(body, "\r")
		if strings.HasPrefix(body, generationMarkerPrefix) && strings.HasSuffix(body, generationMarkerSuffix) {
			continue
		}
		clean.WriteString(line)
	}
	return []byte(clean.String())
}
