package memory

import (
	"context"
)

// CJKDictStatus is the panel/API view of the CJK dictionary state. The
// embedded engine's tokenizer consults the dictionary for Han/Kana
// segmentation of tokens (which reach the embedding, recall's coverage
// scoring, and per-memory statistics); a missing dictionary degrades to
// per-character tokens.
type CJKDictStatus struct {
	Available bool   `json:"available"`
	Source    string `json:"source"`  // file | embedded | none
	Variant   string `json:"variant"` // active variant, "" when none
	Dir       string `json:"dir"`
	Bytes     int64  `json:"bytes"` // on-disk size when source == file
}

// DictManager is the CJK dictionary capability of the embedded engine.
// Downloading is the one network touch and stays an explicit user action —
// never a startup path or background loop (LadyM's own download contract:
// sha256-verified files, atomic install, immediate reload). The remote
// data-plane does not carry the capability; enterprise deployments manage
// the dictionary on the LadyM service itself.
type DictManager interface {
	CJKDictStatus() CJKDictStatus
	CJKDictDownload(ctx context.Context) (CJKDictStatus, error)
}
