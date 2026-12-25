package walk

import (
	"io/fs"
	"os"
	"syscall"
)

// RootFS is root.FS() with no open that waits: a directory swapped for a FIFO
// after it was listed opens at once and fails to read, so the walk passes it
// over, where a blocking open would wait for a writer that no context ends.
func RootFS(root *os.Root) fs.FS { return rootFS{root} }

type rootFS struct{ root *os.Root }

func (r rootFS) Open(name string) (fs.File, error) {
	if !fs.ValidPath(name) {
		return nil, &fs.PathError{Op: "open", Path: name, Err: fs.ErrInvalid}
	}
	f, err := r.root.OpenFile(name, os.O_RDONLY|syscall.O_NONBLOCK, 0)
	if err != nil {
		return nil, err
	}
	return f, nil
}

// OpenDir is root.OpenRoot for a directory below root, with no open that waits.
// OpenRoot alone waits on a FIFO; with "/." after it the name is opened as a
// directory on the way or not at all. The Root's Name ends in "/.".
func OpenDir(root *os.Root, name string) (*os.Root, error) { return root.OpenRoot(name + "/.") }
