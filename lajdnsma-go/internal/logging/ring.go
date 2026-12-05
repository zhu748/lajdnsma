package logging

import "slices"

type entryRing struct {
	entries []Entry
	start   int
}

func (r *entryRing) push(entry Entry, limit int) {
	if len(r.entries) < limit {
		r.entries = append(r.entries, entry)
		return
	}
	r.entries[r.start] = entry
	r.start = (r.start + 1) % len(r.entries)
}

func (r *entryRing) len() int { return len(r.entries) }

func (r *entryRing) at(index int) *Entry {
	return &r.entries[(r.start+index)%len(r.entries)]
}

// appendFrom copies entries in sequence order, starting at the logical index.
func (r *entryRing) appendFrom(dst []Entry, index int) []Entry {
	if index >= r.len() {
		return dst
	}
	offset := r.start + index
	if offset >= r.len() {
		return append(dst, r.entries[offset-r.len():r.start]...)
	}
	return append(append(dst, r.entries[offset:]...), r.entries[:r.start]...)
}

func (r *entryRing) purge(cutoff int64) int {
	if r.start != 0 {
		// Rotate into chronological order before compacting the slice in place.
		slices.Reverse(r.entries[:r.start])
		slices.Reverse(r.entries[r.start:])
		slices.Reverse(r.entries)
		r.start = 0
	}
	n := len(r.entries)
	kept := r.entries[:0]
	for _, entry := range r.entries {
		if entry.CreatedNS >= cutoff {
			kept = append(kept, entry)
		}
	}
	clear(r.entries[len(kept):])
	r.entries = kept
	return n - len(kept)
}
