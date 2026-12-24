package lsp

import "context"

// tsReload has tsserver read again what it holds. It watches the disk
// itself, but answers from before a change for a moment after it. The
// caller holds the server's turn.
func (s *server) tsReload(ctx context.Context, sess session) error {
	// A config file may now list other files than it did.
	sess.ts.listed = ""
	return tsRequest(ctx, sess.conn, "reloadProjects", nil, nil)
}
