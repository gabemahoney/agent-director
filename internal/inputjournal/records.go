// Package inputjournal owns the persisted input protocol, exact proof validation
// and legacy import. Store and transport must reuse these records and validators;
// this package never discovers processes, probes terminals or invokes tmux.
package inputjournal

import (
	"crypto/rand"
	"crypto/sha256"
	"encoding/hex"
	"fmt"
	"regexp"
	"strings"
	"time"
	"unicode"
	"unicode/utf8"
)

// ChunkBytes is the maximum UTF-8 write segment retained by proof matching, and
// the most bytes one write of ordinary text carries: native delivery's chunks
// (Chunks) and, through Split, macOS paced Claude typing's pieces (b.vr5),
// which the Mac check validated at 512 bytes only.
const ChunkBytes = 512

var hexID = regexp.MustCompile(`^[0-9a-f]{16}$`)

// ValidID checks the existing store/launch token spelling.
func ValidID(s string) bool { return hexID.MatchString(s) }

// Identity binds every operation to a single owned launch and process.
type Identity struct {
	StoreID, Token, InstanceID, Socket, PaneID, Starttime, Agent, CWD string
	PID                                                               int
	LifeNumber                                                        int64
}

// Attempt is durable before each potentially delivered write. Payload is private
// evidence retained for passive reconciliation, never an instruction to replay.
type Attempt struct {
	Revision           int64                `json:"revision,omitempty"`
	Confirmation       Evidence             `json:"confirmation,omitempty"`
	RequestID          string               `json:"request_id"`
	Identity           Identity             `json:"identity"`
	Payload            string               `json:"payload"`
	PayloadSHA256      string               `json:"payload_sha256"`
	SnapshotAt         time.Time            `json:"snapshot_at,omitempty"`
	NativeSessionID    string               `json:"native_session_id,omitempty"`
	Watermark          map[string]Watermark `json:"watermark"`
	Phase              string               `json:"phase"`
	BytesAttempted     int                  `json:"bytes_attempted"`
	EnterAttempted     bool                 `json:"enter_attempted"`
	ManualInterference bool                 `json:"manual_interference"`
	LastQueue          *int                 `json:"last_queue,omitempty"`
	Proof              *Proof               `json:"proof,omitempty"`
}

type Watermark struct {
	Size           int64
	PrefixSHA256   string
	SessionID      string
	MetadataSHA256 string
}
type Proof struct {
	Path, SessionID, RecordID, RawSHA256 string
	Offset                               int64
	// A byte slice is base64 in the journal: nesting a RawMessage would compact
	// whitespace and HTML-escape evidence after its exact bytes were hashed.
	// Legacy object-valued Raw fields fail decoding rather than becoming proof.
	Raw []byte
}

// Capability is the pinned provider contract stored with a launch.
type Capability struct {
	Agent, Version, SessionID, CWD, Socket, Token, InstanceID, Transcript string
	Created                                                               time.Time
	Safe                                                                  bool
	KeymapPinned                                                          bool
}

// NewAttempt allocates an observation-only request identity and initial snapshot.
func NewAttempt(id Identity, text string, watermark map[string]Watermark) (*Attempt, error) {
	buf := make([]byte, 16)
	if _, err := rand.Read(buf); err != nil {
		return nil, err
	}
	return &Attempt{RequestID: hex.EncodeToString(buf), Identity: id, Payload: text, PayloadSHA256: Hash([]byte(text)), SnapshotAt: time.Now().UTC(), Watermark: watermark, Phase: "attempt_started"}, nil
}

// Hash returns the SHA-256 of exact evidence bytes.
func Hash(data []byte) string { sum := sha256.Sum256(data); return hex.EncodeToString(sum[:]) }

// Chunks rejects terminal controls and command modes before any bytes are sent,
// then splits text as Split does. LF is preserved, CR is removed by the API
// before this validation.
func Chunks(text string) ([]string, error) {
	if !utf8.ValidString(text) {
		return nil, fmt.Errorf("ordinary text must be valid UTF-8")
	}
	trim := strings.TrimLeftFunc(text, unicode.IsSpace)
	if trim == "" || strings.HasPrefix(trim, "/") || strings.HasPrefix(trim, "!") {
		return nil, fmt.Errorf("empty input and command modes require a manual pane operation")
	}
	for _, r := range text {
		if (unicode.IsControl(r) && r != '\n') || r == 0x2028 || r == 0x2029 {
			return nil, fmt.Errorf("unsupported ordinary-text control character")
		}
	}
	return Split(text), nil
}

// Split cuts text into pieces of at most ChunkBytes bytes. Each cut falls
// before a UTF-8 rune start, searching back from ChunkBytes; with none found
// (text that is not UTF-8) the cut is at ChunkBytes, so every piece advances
// and the pieces join to text. It delegates to SplitAt, the one splitter of
// text into writes: use it for every such split, and never write another.
func Split(text string) []string {
	return SplitAt(text, ChunkBytes)
}

// SplitAt applies Split's cutting rule with a different byte limit. Reuse it
// for typed tmux input as well as ordinary input. size must be at least
// utf8.UTFMax so a valid rune always fits in a piece.
func SplitAt(text string, size int) []string {
	if size < utf8.UTFMax {
		panic("inputjournal.SplitAt: size must be at least utf8.UTFMax")
	}
	var pieces []string
	for len(text) > 0 {
		n := min(size, len(text))
		for n > 0 && n < len(text) && !utf8.RuneStart(text[n]) {
			n--
		}
		if n == 0 {
			n = min(size, len(text))
		}
		pieces = append(pieces, text[:n])
		text = text[n:]
	}
	return pieces
}
