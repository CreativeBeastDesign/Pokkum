package packager

import (
	"context"
	"crypto/sha256"
	"encoding/binary"
	"fmt"
	"io/fs"
	"path/filepath"
	"time"

	"github.com/CreativeBeastDesign/pokkum/internal/adapters/pruneutils"
)

// dependencyEpochSpan bounds the timestamps dependencyTreeEpoch can return to
// 1970-01-01 .. ~2004-01-10 (2^30 seconds). Every value in it is decades
// before any real SOURCE_DATE_EPOCH, so a header carrying one is recognisably
// "a dependency layer's pinned time", never someone's build time.
const dependencyEpochSpan = 1 << 30

// dependencyTreeEpoch returns the tar timestamp for a dependency tree layer
// (/app/node_modules, /app/vendor, /app/native): a pure function of the tree's
// shape, never of the commit being built.
//
// Why not SOURCE_DATE_EPOCH: these trees are fixed by the lockfile, not by the
// commit. Stamping them with the commit time (as they were until 2026-12-05)
// changed their diffID on every commit, so a one-line app change re-uploaded
// and re-pulled the whole dependency layer — the same failure 1675d4c fixed for
// the Bun/init/static layers, left in place here.
//
// Why not one constant like pinnedImmutableBinaryEpoch: a server that serves
// files out of node_modules with mtime-based ETags (sirv's "W/size-mtime") would
// then keep a file's ETag across a dependency upgrade that kept its size. Deriving
// the time from the tree means it moves when the dependency set moves.
//
// The fingerprint is the relative path and size of every regular file the
// layer keeps (the same IsExcludedDir/IsJunk filter buildDirectoryTreeLayer
// applies with the same pruneOpts), in WalkDir's lexical order — exactly the
// attributes of an entry that survive into the layer, so a stray .DS_Store or a
// pruned README on one machine cannot move the timestamp of identical layer
// bytes. It reads no file contents: that keeps it a
// stat walk, at the cost of not moving for an edit that changes no size or path
// anywhere in the tree — acceptable, since the only consequence is that ETag
// edge case, and the layer bytes themselves are still exact.
func dependencyTreeEpoch(ctx context.Context, dir string, pruneOpts pruneutils.PruneOptions) (time.Time, error) {
	h := sha256.New()
	junk := pruneutils.NewMatcher(pruneOpts)
	err := filepath.WalkDir(dir, func(path string, d fs.DirEntry, walkErr error) error {
		if walkErr != nil {
			return walkErr
		}
		if err := ctx.Err(); err != nil {
			return err
		}
		if d.IsDir() && path != dir {
			rel, err := filepath.Rel(dir, path)
			if err != nil {
				return err
			}
			if pruneutils.IsExcludedDir(filepath.ToSlash(rel), pruneOpts) {
				return filepath.SkipDir
			}
			return nil
		}
		if !d.Type().IsRegular() {
			// Directories, symlinks and specials never reach the layer as
			// themselves (writeEntry normalises every mode to 0555 and the tree
			// walk keeps regular files only), so they must not reach the
			// fingerprint either: anything the layer ignores but the fingerprint
			// sees — a checkout's umask, a filesystem's directory size — would
			// make two machines disagree on a layer whose bytes they agree on.
			return nil
		}
		rel, err := filepath.Rel(dir, path)
		if err != nil {
			return err
		}
		if junk.IsJunk(rel, false) {
			return nil
		}
		info, err := d.Info()
		if err != nil {
			return err
		}
		fmt.Fprintf(h, "%s\x00%d\x01", filepath.ToSlash(rel), info.Size())
		return nil
	})
	if err != nil {
		return time.Time{}, fmt.Errorf("packager: fingerprint dependency tree %s: %w", dir, err)
	}
	sum := h.Sum(nil)
	return time.Unix(int64(binary.BigEndian.Uint64(sum[:8])%dependencyEpochSpan), 0).UTC(), nil
}
