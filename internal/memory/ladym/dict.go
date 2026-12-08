package ladym

import (
	"context"
	"fmt"
	"os"
	"path/filepath"

	ladymstorage "github.com/ProjAnvil/LadyM/storage"

	"github.com/projanvil/woca/internal/memory"
)

// DefaultDictDir returns ~/.woca/dict (empty on home-dir failure). The
// dictionary lives under woca's home; LadyM's own default (~/.ladyM/dict)
// is another application's home.
func DefaultDictDir() string {
	home, err := os.UserHomeDir()
	if err != nil {
		return ""
	}
	return filepath.Join(home, ".woca", "dict")
}

// memory.CJKDictStatus implements memory.DictManager: a read over LadyM's global
// tokenizer state (the dict dir was routed at Build time).
func (l *LadyM) CJKDictStatus() memory.CJKDictStatus {
	st := ladymstorage.CJKDictStatusNow()
	return memory.CJKDictStatus{
		Available: st.Available, Source: st.Source, Variant: string(st.Variant),
		Dir: st.Dir, Bytes: st.Bytes,
	}
}

// CJKDictDownload implements memory.DictManager: fetch, verify, install, reload —
// one blocking call (~9MB over CDN mirrors). Failure leaves the previously
// installed dictionary coherent (downloads complete before anything is
// written into place).
func (l *LadyM) CJKDictDownload(_ context.Context) (memory.CJKDictStatus, error) {
	st, err := ladymstorage.DownloadCJKDictTo("", l.dictDir, "")
	if err != nil {
		return memory.CJKDictStatus{}, fmt.Errorf("memory: cjk dict download: %w", err)
	}
	return memory.CJKDictStatus{
		Available: st.Available, Source: st.Source, Variant: string(st.Variant),
		Dir: st.Dir, Bytes: st.Bytes,
	}, nil
}
