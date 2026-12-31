// Package gitproposal holds what kaddie-tools, kaddie-ui and
// kaddie-git-adapter must agree on about a Git proposal (GitOps §7.1.2, §17):
// the checks on its paths and text, how its edits apply to the base commit,
// the manifests they declare, and whether it may be pushed.
//
// It reads no repository itself: the caller gives it a Base. It must not
// import pkg/proposal, which kaddie-git-adapter doesn't link.
package gitproposal

// Reason is a stable code for a finding or an EditError. Once released, a
// code never changes meaning.
type Reason string

// Item 1: kaddie-tools refuses a proposal with any of these.
const (
	// Malformed: the edits break the format of GitOps §5.1, re-checked so
	// that no component depends on the CRD schema.
	Malformed              Reason = "Malformed"
	InvalidBaseSHA         Reason = "InvalidBaseSHA"
	UnregisteredRepository Reason = "UnregisteredRepository"
)

// Item 2.
const (
	NonCanonicalPath Reason = "NonCanonicalPath"
	// DuplicatePath: two edits have the same path in canonical form.
	DuplicatePath Reason = "DuplicatePath"
)

// Item 3.
const (
	HighRiskPath Reason = "HighRiskPath"
	// ExternalSource: the edit adds or changes a chart dependency or a remote
	// Kustomize source.
	ExternalSource Reason = "ExternalSource"
	EncryptedFile  Reason = "EncryptedFile"
	// NonRegularFile: the base has a symlink or a submodule at the path. It is
	// item 6 as well.
	NonRegularFile Reason = "NonRegularFile"
)

// Item 4.
const (
	InvalidUTF8         Reason = "InvalidUTF8"
	RedactedPlaceholder Reason = "RedactedPlaceholder"
	InvisibleCharacter  Reason = "InvisibleCharacter"
	// InvalidYAML: created content parses neither as YAML nor as JSON, in a
	// file that isn't Markdown.
	InvalidYAML Reason = "InvalidYAML"
	// ParserLimit: the content nests too deeply or its aliases expand too far.
	ParserLimit Reason = "ParserLimit"
)

// Item 7: the reasons only an EditError has. It also uses Malformed,
// DuplicatePath and EncryptedFile.
const (
	InvalidPath    Reason = "InvalidPath"
	NoMatch        Reason = "NoMatch"
	SeveralMatches Reason = "SeveralMatches"
	FileExists     Reason = "FileExists"
	FileMissing    Reason = "FileMissing"
	NotAFile       Reason = "NotAFile"
	// NotADirectory: a parent of the path is, or becomes, a file.
	NotADirectory  Reason = "NotADirectory"
	BinaryFile     Reason = "BinaryFile"
	FileTooLarge   Reason = "FileTooLarge"
	NoLongerParses Reason = "NoLongerParses"
)

// Item 9.
const UnconsumedPath Reason = "UnconsumedPath"

// NoEdit is Finding.Edit for a finding about the whole proposal.
const NoEdit = -1

// Finding is one check a proposal fails. It holds codes, indexes and fixed
// text only, never a path or content.
type Finding struct {
	Reason Reason `json:"reason"`
	// Edit is the index in spec.git.edits, or NoEdit.
	Edit        int    `json:"edit"`
	Explanation string `json:"explanation"`
}
