package trigger

import (
	"crypto/sha256"
	"encoding/binary"
	"sort"
	"strings"
	"sync"
	"unicode/utf8"

	"txp/internal/model"
	"txp/internal/proto/insertproto"
)

// TriggerMatch identifies a matched template alias and backspace count.
type TriggerMatch struct {
	TemplateID string
	Alias      string
	Activation model.ActivationMode
	Backspaces int // Number of characters (runes) typed for the alias.
}

type indexedEntry struct {
	templateID string
	alias      string
	runes      []rune
	mode       model.ActivationMode
}

// Index is an immutable compiled lookup table for active triggers of a RuntimeSnapshot.
type Index struct {
	rulesHash  [32]byte
	byMode     map[model.ActivationMode][]indexedEntry
	maxRuneLen int
	Conflicts  []model.TriggerConflict
	Overlaps   []model.TriggerConflict // Simultaneous suffix overlaps (longest wins).
}

// BuildIndex compiles an immutable trigger index from a validated Catalog.
// Disabled and Manual templates are excluded from active recognition.
func BuildIndex(cat *model.Catalog) *Index {
	idx := &Index{
		byMode: make(map[model.ActivationMode][]indexedEntry),
	}
	if cat == nil {
		idx.rulesHash = sha256.Sum256(nil)
		return idx
	}
	idx.Conflicts = model.CheckTriggerConflicts(cat.Templates)

	for _, tpl := range cat.Templates {
		if !tpl.Enabled || tpl.Activation == model.ActivationManual {
			continue
		}
		for _, alias := range tpl.Triggers {
			runes := []rune(alias)
			if len(runes) == 0 {
				continue
			}
			if len(runes) > idx.maxRuneLen {
				idx.maxRuneLen = len(runes)
			}
			idx.byMode[tpl.Activation] = append(idx.byMode[tpl.Activation], indexedEntry{
				templateID: tpl.ID,
				alias:      alias,
				runes:      runes,
				mode:       tpl.Activation,
			})
		}
	}
	for mode := range idx.byMode {
		entries := idx.byMode[mode]
		sort.Slice(entries, func(i, j int) bool {
			if len(entries[i].runes) != len(entries[j].runes) {
				return len(entries[i].runes) > len(entries[j].runes) // longest first
			}
			if entries[i].alias != entries[j].alias {
				return entries[i].alias < entries[j].alias
			}
			return entries[i].templateID < entries[j].templateID
		})
		idx.byMode[mode] = entries
	}
	// Detect simultaneous suffix overlaps within the same activation mode (where longest wins).
	for _, entries := range idx.byMode {
		for i := 0; i < len(entries); i++ {
			for j := i + 1; j < len(entries); j++ {
				if strings.HasSuffix(entries[i].alias, entries[j].alias) {
					idx.Overlaps = append(idx.Overlaps, model.TriggerConflict{
						Kind:      "simultaneous_overlap",
						AliasA:    entries[i].alias,
						TemplateA: entries[i].templateID,
						AliasB:    entries[j].alias,
						TemplateB: entries[j].templateID,
					})
				}
			}
		}
	}
	// Only matching rules contribute: UI labels, file contents and list order do not.
	h := sha256.New()
	modes := []model.ActivationMode{model.ActivationImmediate, model.ActivationSpace, model.ActivationTab, model.ActivationEnter}
	var length [8]byte
	for _, mode := range modes {
		for _, entry := range idx.byMode[mode] {
			for _, value := range []string{string(mode), entry.templateID, entry.alias} {
				binary.LittleEndian.PutUint64(length[:], uint64(len(value)))
				h.Write(length[:])
				h.Write([]byte(value))
			}
		}
	}
	copy(idx.rulesHash[:], h.Sum(nil))
	return idx
}

func (i *Index) MaxRuneLen() int {
	if i == nil {
		return 0
	}
	return i.maxRuneLen
}

// SameRules compares only the alias-to-template matching behavior. Metadata,
// source text, diagnostic ordering and catalog ordering do not affect it.
func (i *Index) SameRules(other *Index) bool {
	if i == nil || other == nil {
		return i.MaxRuneLen() == 0 && other.MaxRuneLen() == 0
	}
	return i.rulesHash == other.rulesHash
}

func (i *Index) matchSuffix(buf []rune, mode model.ActivationMode) (TriggerMatch, bool) {
	if i == nil {
		return TriggerMatch{}, false
	}
	entries := i.byMode[mode]
	for _, e := range entries { // sorted longest-first
		if len(buf) < len(e.runes) {
			continue
		}
		off := len(buf) - len(e.runes)
		matched := true
		for k := range e.runes {
			if buf[off+k] != e.runes[k] {
				matched = false
				break
			}
		}
		if matched {
			return TriggerMatch{
				TemplateID: e.templateID,
				Alias:      e.alias,
				Activation: mode,
				Backspaces: len(e.runes),
			}, true
		}
	}
	return TriggerMatch{}, false
}

// Recognizer is a deterministic, RAM-bounded trigger recognizer free of GUI/Win32 dependencies.
type Recognizer struct {
	mu      sync.Mutex
	index   *Index
	buf     []rune
	paused  bool
	tracker insertproto.ActivationTracker
}

func NewRecognizer(idx *Index) *Recognizer {
	return &Recognizer{index: idx}
}

// SwapIndex publishes an immutable index. Reloads with identical matching rules
// preserve partially typed aliases; actual rule changes clear that history.
func (r *Recognizer) SwapIndex(idx *Index) {
	r.mu.Lock()
	defer r.mu.Unlock()
	same := r.index.SameRules(idx)
	r.index = idx
	if !same {
		r.resetLocked()
	}
}

func (r *Recognizer) SetPaused(paused bool) {
	r.mu.Lock()
	defer r.mu.Unlock()
	r.paused = paused
	if paused {
		r.resetLocked()
	}
}

func (r *Recognizer) IsPaused() bool {
	r.mu.Lock()
	defer r.mu.Unlock()
	return r.paused
}

func (r *Recognizer) Reset() {
	r.mu.Lock()
	defer r.mu.Unlock()
	r.resetLocked()
}

func (r *Recognizer) resetLocked() {
	r.buf = r.buf[:0]
}

func (r *Recognizer) BufferLen() int {
	r.mu.Lock()
	defer r.mu.Unlock()
	return len(r.buf)
}

func (r *Recognizer) OnBackspace() {
	r.mu.Lock()
	defer r.mu.Unlock()
	if len(r.buf) > 0 {
		r.buf = r.buf[:len(r.buf)-1]
	}
}

// OnForeignSyntheticInput resets recognition without appending synthetic text.
func (r *Recognizer) OnForeignSyntheticInput() {
	r.Reset()
}

// FeedText appends typed runes (ignoring invalid/control input) and checks Immediate triggers.
func (r *Recognizer) FeedText(s string) (TriggerMatch, bool) {
	r.mu.Lock()
	defer r.mu.Unlock()
	if r.paused || r.index == nil || r.index.MaxRuneLen() == 0 {
		return TriggerMatch{}, false
	}
	if !utf8.ValidString(s) {
		r.resetLocked()
		return TriggerMatch{}, false
	}
	for _, ch := range s {
		r.buf = append(r.buf, ch)
		if max := r.index.MaxRuneLen(); len(r.buf) > max {
			r.buf = r.buf[len(r.buf)-max:]
		}
		if m, ok := r.index.matchSuffix(r.buf, model.ActivationImmediate); ok {
			// Replacement text is synthetic and cannot continue the typed prefix.
			r.resetLocked()
			return m, true
		}
	}
	return TriggerMatch{}, false
}

type ConfirmOutcome struct {
	Absorb bool
	Match  *TriggerMatch
}

// OnConfirmKey handles Space/Tab/Enter press/repeat/release lifecycle.
// On KeyDown with a matching suffix, the full down/repeat/up cycle is absorbed;
// if no trigger matches, the buffer resets and the key passes through.
func (r *Recognizer) OnConfirmKey(key insertproto.ConfirmKey, phase insertproto.KeyPhase, executorBusy bool) ConfirmOutcome {
	r.mu.Lock()
	defer r.mu.Unlock()
	var mode model.ActivationMode
	switch key {
	case insertproto.ConfirmSpace:
		mode = model.ActivationSpace
	case insertproto.ConfirmTab:
		mode = model.ActivationTab
	case insertproto.ConfirmEnter:
		mode = model.ActivationEnter
	default:
		return ConfirmOutcome{}
	}

	var matched TriggerMatch
	hasMatch := false
	if !r.paused && r.index != nil && phase == insertproto.PhaseDown && !r.tracker.IsAbsorbing() {
		matched, hasMatch = r.index.matchSuffix(r.buf, mode)
	}

	step := r.tracker.HandleConfirmKey(key, phase, hasMatch, executorBusy)
	if step.TriggerFired {
		r.resetLocked()
		mCopy := matched
		return ConfirmOutcome{Absorb: true, Match: &mCopy}
	}
	if step.Absorb {
		return ConfirmOutcome{Absorb: true}
	}

	// Non-matching confirming/delimiter key or busy rejection resets accumulated trigger buffer.
	if phase == insertproto.PhaseDown {
		r.resetLocked()
	}
	return ConfirmOutcome{Absorb: false}
}
