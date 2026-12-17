// The static file fact family: the observation of one declared file's content
// at a request boundary, stated as the fact it is — which agent read it, which
// path and kind it names, the content version it fixed and the content itself
// — with no generation, publication or reload dimension.
//
// A file fact is static control-plane material: it names a content version the
// request boundary read, never a structural publication or a config change. A
// reader projects the content from the fact it reads, and the same content
// always answers the same identity so a retry files no second fact.
package event

import (
	"crypto/sha256"
	"encoding/hex"
	"strconv"
	"time"

	"trpc.group/trpc-go/trpc-agent-go/model"
)

// TypeFileFact is the frozen type of a static file content fact.
const TypeFileFact = "file_fact"

// FileFactSourceFile is the trigger source stamp of a file fact: the request
// boundary observed the file content and filed the fact.
const FileFactSourceFile = "file"

// MetaKeyFileFactPath, MetaKeyFileFactKind and MetaKeyFileFactVersion name the
// metadata entries a file fact carries beside the frozen trigger source stamp:
// the declared file reference path, its kind and the content version read.
const (
	// MetaKeyFileFactPath names the declared file reference path.
	MetaKeyFileFactPath = "file_fact_path"
	// MetaKeyFileFactKind names the declared file reference kind.
	MetaKeyFileFactKind = "file_fact_kind"
	// MetaKeyFileFactVersion names the content version the boundary fixed.
	MetaKeyFileFactVersion = "file_fact_version"
)

// FileFact is one static file content fact: the identity of the observation,
// the agent whose file face it belongs to, the file reference it names and the
// description carrying the header and content the request boundary read.
type FileFact struct {
	// ID is the identity of the fact: the content-addressed key the read is
	// quoted by, derived from the agent, the file reference and the description.
	ID EventID
	// AgentID names the agent whose declared file face the fact observes.
	AgentID AgentID
	// Path is the declared file reference path.
	Path string
	// Kind is the declared file reference kind.
	Kind string
	// Version is the content version the boundary computed for the content.
	Version string
	// Description carries the header line and the content in one value, so the
	// fact stays self-contained on the chain.
	Description string
}

// FileFactFor returns the static file fact of one boundary read: the identity
// is content-addressed over the agent, the file reference and the description,
// so the same content always answers the same identity and a re-read files no
// second fact. The filing moment stays zero for the log to stamp on first
// filing.
func FileFactFor(agentID AgentID, path, kind, version, description string) FileFact {
	sum := sha256.Sum256([]byte(string(agentID) + "\x00" + path + "\x00" + kind + "\x00" + version + "\x00" + description + "\x00" + FileFactSourceFile))
	return FileFact{
		ID:          EventID("file-" + hex.EncodeToString(sum[:8])),
		AgentID:     agentID,
		Path:        path,
		Kind:        kind,
		Version:     version,
		Description: description,
	}
}

// Event renders the file fact as the event it commits as: the frozen type, the
// fact identity as the event key, the agent as the owner, the file entries and
// the trigger source stamp in the event metadata, and the description as the
// message content. The fact carries no generation or publication metadata.
func (f FileFact) Event(at time.Time) Event {
	if at.IsZero() {
		at = time.Now().UTC()
	}
	summary := f.Description
	if summary == "" {
		summary = "file " + strconv.Quote(f.Path) + " kind=" + f.Kind + " version=" + f.Version
	}
	return Event{
		Key:       f.ID,
		Type:      TypeFileFact,
		Timestamp: at,
		Meta: map[string]string{
			MetaKeyEventSummary:    summary,
			MetaKeyTriggerSource:   FileFactSourceFile,
			MetaKeyFileFactPath:    f.Path,
			MetaKeyFileFactKind:    f.Kind,
			MetaKeyFileFactVersion: f.Version,
		},
		Message: model.Message{Role: model.RoleSystem, Content: f.Description},
		Owner:   Address{AgentID: f.AgentID},
	}
}

// FactKey returns the fact's identity as a fact key.
func (f FileFact) FactKey() string { return string(f.ID) }

// FactType returns the frozen type a file fact is read as.
func (f FileFact) FactType() string { return TypeFileFact }

// The static file fact family satisfies the fact category contract.
var _ Fact = FileFact{}
