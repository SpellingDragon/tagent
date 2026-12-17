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
	osexec "os/exec"
	"strconv"
	"strings"
	"sync"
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
	// errSessionNameInvalid reports a resource key that is not a usable session name.
	errSessionNameInvalid = errors.New("exec: the resource key is not a usable tmux session name")
	// errSessionExists reports a key whose session is already running.
	errSessionExists = errors.New("exec: the tmux session is already running under that key")
	// errCommandMissing reports a declaration that names no command.
	errCommandMissing = errors.New("exec: the declaration names no command")
)

// NewTmuxExecutor returns the executor over the tmux sessions of this system. A
// system whose PATH carries no tmux binary is refused by name, so no executor
// exists that cannot start a session. The availability verdict is the real PATH
// probe of IsTmuxAvailable.
func NewTmuxExecutor() (*TmuxExecutor, error) {
	return newTmuxExecutor(IsTmuxAvailable)
}

// NewDeferredTmuxExecutor returns the executor port over the tmux sessions of
// this system, resolved on the first call instead of at construction. A process
// that mounts the execution consumer before any declaration grants the exec face
// builds nothing here until a call of that face needs the sessions, and the
// construction verdict of the first call is the one NewTmuxExecutor answers: a
// system without tmux is refused by name at that call, never read as a working
// executor that fails later.
func NewDeferredTmuxExecutor() Executor {
	return &deferredExecutor{}
}

// deferredExecutor defers the tmux executor construction to the first call. The
// manager in front of it refuses a call whose system capability is missing
// before any method here runs, so a deferred resolution never turns a capability
// refusal into a construction error.
type deferredExecutor struct {
	mu      sync.Mutex
	backend Executor
}

// resolve reports the tmux executor, building it on the first call.
func (e *deferredExecutor) resolve() (Executor, error) {
	e.mu.Lock()
	defer e.mu.Unlock()
	if e.backend != nil {
		return e.backend, nil
	}
	built, err := newTmuxExecutor(IsTmuxAvailable)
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

// newTmuxExecutor returns the executor beside the given availability probe.
func newTmuxExecutor(probe func() bool) (*TmuxExecutor, error) {
	if probe == nil || !probe() {
		return nil, ErrTmuxUnavailable
	}
	return &TmuxExecutor{
		startWindow:   tmuxStartWindow,
		pollInterval:  tmuxPollInterval,
		commandWindow: tmuxCommandWindow,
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
// is also written to the session's exit record, so an ending tmux did not keep
// still answers the status the command ended with. The call answers once the new
// session has produced its first frame, or once the bounded observation window
// passed without one. A key whose session already runs is refused instead of
// opened a second time. Every start mints a random generation token, binds the
// exit record to it and makes the wrapper write a marker line of that token
// before and after the command; a captured frame is only answered as this
// generation's output once that marker was observed.
func (e *TmuxExecutor) Start(ctx context.Context, decl ExecutionDecl) (ResourceKey, error) {
	name, err := sessionNameOf(decl.Resource)
	if err != nil {
		return ResourceKey{}, err
	}
	if strings.TrimSpace(decl.Command) == "" {
		return ResourceKey{}, errCommandMissing
	}
	exists, err := e.sessionExists(ctx, name)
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
	record := newExitRecord(name, token)
	e.setGeneration(decl.Resource, tmuxGeneration{token: token})
	started := false
	defer func() {
		if started {
			return
		}
		e.forgetGeneration(decl.Resource)
		clearExitRecord(name)
	}()
	args := []string{"new-session", "-d", "-s", name}
	if decl.Dir != "" {
		args = append(args, "-c", decl.Dir)
	}
	if _, startErr := e.tmux(ctx, args...); startErr != nil {
		created, probeErr := e.sessionExists(ctx, name)
		if probeErr != nil || !created {
			return ResourceKey{}, startErr
		}
	}
	if _, err := e.tmux(ctx, "set-option", "-w", "-t", name, "remain-on-exit", "on"); err != nil {
		_, _ = e.tmux(ctx, "kill-session", "-t", name)
		return ResourceKey{}, err
	}
	kept, err := e.tmux(ctx, "show-options", "-w", "-v", "-t", name, "remain-on-exit")
	if err != nil {
		_, _ = e.tmux(ctx, "kill-session", "-t", name)
		return ResourceKey{}, err
	}
	if setting := strings.TrimSpace(kept); setting != "on" {
		_, _ = e.tmux(ctx, "kill-session", "-t", name)
		return ResourceKey{}, fmt.Errorf("exec: the tmux window of %s kept remain-on-exit %q, want on", name, setting)
	}
	respawn := []string{"respawn-pane", "-k", "-t", name}
	if decl.Dir != "" {
		respawn = append(respawn, "-c", decl.Dir)
	}
	respawn = append(respawn, commandLineWithDrain(decl, record, token))
	if _, err := e.tmux(ctx, respawn...); err != nil {
		_, _ = e.tmux(ctx, "kill-session", "-t", name)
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
	names, err := e.sessionNames(ctx)
	if err != nil {
		return ProbeResult{State: ProbeUnknown, Detail: err.Error()}, nil
	}
	if !containsName(names, name) {
		return ProbeResult{State: ProbeDead, Detail: "the session is absent from the tmux session list"}, nil
	}
	paneDead, err := e.tmux(ctx, "display-message", "-p", "-t", name, "#{pane_dead}")
	if err != nil {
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
	out, err := e.tmux(ctx, "capture-pane", "-p", "-S", "-", "-t", name)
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
	generation, hasGeneration := e.generationOf(key)
	names, err := e.sessionNames(ctx)
	if err != nil {
		evidence.Reason = err.Error()
		return evidence, err
	}
	if !containsName(names, name) {
		if !sleepContext(ctx, tmuxStopRecheckGap) {
			clearExitRecord(name)
			e.forgetGeneration(key)
			evidence.Confirmed = true
			return evidence, nil
		}
		again, againErr := e.sessionNames(ctx)
		if againErr != nil {
			evidence.Reason = againErr.Error()
			return evidence, againErr
		}
		if !containsName(again, name) {
			clearExitRecord(name)
			e.forgetGeneration(key)
			evidence.Confirmed = true
			return evidence, nil
		}
	}
	paneDeath, deadErr := e.tmux(ctx, "display-message", "-p", "-t", name, "#{pane_dead} #{pane_dead_status}")
	if deadErr == nil {
		fields := strings.Fields(paneDeath)
		if len(fields) > 0 && fields[0] == "1" {
			recorded := -1
			if hasGeneration {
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
	if _, killErr := e.tmux(ctx, "kill-session", "-t", name); killErr != nil {
		absent, probeErr := e.sessionAbsent(ctx, name)
		if probeErr == nil && absent {
			clearExitRecord(name)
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
	absent, err := e.sessionAbsent(ctx, name)
	if err != nil {
		evidence.Reason = err.Error()
		return evidence, err
	}
	if !absent {
		evidence.Reason = "the session survived the stop request"
		return evidence, nil
	}
	clearExitRecord(name)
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

// tmux runs one tmux client invocation under the command window and reports its
// standard output beside the tmux diagnostic of a failed call.
func (e *TmuxExecutor) tmux(ctx context.Context, args ...string) (string, error) {
	window := e.commandWindow
	if window <= 0 {
		window = tmuxCommandWindow
	}
	callCtx, cancel := context.WithTimeout(ctx, window)
	defer cancel()
	cmd := osexec.CommandContext(callCtx, "tmux", args...)
	var stdout, stderr bytes.Buffer
	cmd.Stdout = &stdout
	cmd.Stderr = &stderr
	if err := cmd.Run(); err != nil {
		detail := strings.TrimSpace(stderr.String())
		if detail == "" {
			return stdout.String(), fmt.Errorf("exec: tmux %s: %w", args[0], err)
		}
		return stdout.String(), fmt.Errorf("exec: tmux %s: %w: %s", args[0], err, detail)
	}
	return stdout.String(), nil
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
	if err == nil {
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
// marker lines carry and whether a captured frame has already proven the token
// present.
type tmuxGeneration struct {
	token  string
	proven bool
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
