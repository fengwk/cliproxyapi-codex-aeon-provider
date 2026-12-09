package aeon

import (
	"crypto/sha256"
	"hash"
	"io"
)

// TextHistory carries the exact, role-aware digest of a client's full transcript.
// Only a matching completed digest in the same nonempty CPA session may resume
// a thread without a previous_response_id. The in-memory index stores no text.
type TextHistory struct {
	Prefix, Full [sha256.Size]byte
	HasPrefix    bool
	Delta        string // new user text only, never assistant or tool data
}

func historyDigest(prev [sha256.Size]byte, role string) hash.Hash {
	h := sha256.New()
	h.Write(prev[:])
	io.WriteString(h, role)
	h.Write([]byte{0})
	return h
}

func AppendTextTurn(prev [sha256.Size]byte, role, text string) [sha256.Size]byte {
	h := historyDigest(prev, role)
	io.WriteString(h, text)
	var digest [sha256.Size]byte
	h.Sum(digest[:0])
	return digest
}
