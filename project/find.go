package project

import (
	"context"
	"io/fs"

	"github.com/ChristopherDavenport/agentecosystem/internal/walk"
)

// FindOptions bounds Find. A zero field takes its default.
type FindOptions struct {
	// MaxDepth, MaxDirs, MaxEntries and Skip bound the walk as
	// checks.Options do (defaults 12, 5000, MaxDirs*64, the usual skips).
	MaxDepth, MaxDirs, MaxEntries int
	Skip                          []string
	// MaxFileBytes is the largest file read: 256 KiB.
	MaxFileBytes int64
	// MaxFiles is how many files are returned: 16.
	MaxFiles int
}

// Skipped is a workspace.md that was found and not returned.
type Skipped struct {
	Path   string `json:"path"`
	Reason string `json:"reason"`
}

// Report says what Find left out.
type Report struct {
	DirsCut    bool      `json:"dirsCut,omitempty"`
	EntriesCut bool      `json:"entriesCut,omitempty"`
	Skipped    []Skipped `json:"skipped,omitempty"`
}

// Find finds the workspace.md files of a tree with the walk checks.Discover
// uses (its skips and bounds on depth, directories and entries). It follows
// no symbolic link but those that walk enters and returns regular files only, each within
// MaxFileBytes, at most MaxFiles of them; the rest are in the report with
// the reason. It reads no file.
func Find(ctx context.Context, fsys fs.FS, o FindOptions) (paths []string, report Report, err error) {
	if o.MaxFileBytes <= 0 {
		o.MaxFileBytes = 256 << 10
	}
	if o.MaxFiles <= 0 {
		o.MaxFiles = 16
	}
	hits, rep, err := walk.Files(ctx, fsys, FileName, walk.Options{
		MaxDepth: o.MaxDepth, MaxDirs: o.MaxDirs, MaxEntries: o.MaxEntries, Skip: o.Skip,
	})
	report.DirsCut, report.EntriesCut = rep.DirsCut, rep.EntriesCut
	if err != nil {
		return nil, report, err
	}
	for _, h := range hits {
		switch {
		case h.Size > o.MaxFileBytes:
			report.Skipped = append(report.Skipped, Skipped{h.Path, "larger than the size bound"})
		case len(paths) >= o.MaxFiles:
			report.Skipped = append(report.Skipped, Skipped{h.Path, "more files than the bound"})
		default:
			paths = append(paths, h.Path)
		}
	}
	return paths, report, nil
}
