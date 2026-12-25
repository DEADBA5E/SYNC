package command

import (
	"context"
	"fmt"
	"io"
	"os"
	"path"
	"path/filepath"
	"slices"
	"strings"
	"time"

	"github.com/DEADBA5E/CDB/cli"
	"github.com/DEADBA5E/CDB/source"
	"github.com/cockroachdb/errors"

	"github.com/DEADBA5E/SYNC/internal/drive"
	"github.com/DEADBA5E/SYNC/internal/library"
)

var formats = []string{"pdb", "onelibrary", "both"}

type tool struct{ err, out io.Writer }

func New(stdout, stderr io.Writer) cli.Tool {
	t := tool{err: stderr, out: stdout}
	return cli.Tool{
		About:    "deadsync writes a DJ library to a USB drive or SD card that Pioneer players read.",
		Commands: []cli.Command{t.export(), t.verify()},
		Name:     "deadsync",
		Notes:    "SRC is a music folder or a .cdb library (default: the current folder).",
		Usage:    "[SRC]",
	}
}

func (t tool) export() cli.Command {
	fl := cli.NewFlags("export")
	force := fl.Bool("force", false, "replace a library on the drive that deadsync didn't write")
	format := fl.String("format", "both", "NAME|databases to write: pdb, onelibrary or both; newer players\nignore the pdb when both are there")
	plan := fl.Bool("n", false, "show what would change, without writing anything")
	out := fl.String("o", "", "DRIVE|folder the drive is mounted on, such as /Volumes/USB")
	check := fl.Bool("verify", false, "afterwards, read everything back and compare it with the source")
	return cli.Command{
		About: `Bring a drive up to date with a library: its tracks, playlists, cues, beat grids,
waveforms and artwork. Only what changed is written. Play histories and My Tags on the
drive are kept.

The databases are replaced last, so a drive whose export was stopped still has its old
library. With -verify the drive is ready to play before the check starts.`,
		Args:    "[SRC]",
		Flags:   fl,
		MaxArgs: 1,
		Run: func(ctx context.Context, args []string) error {
			if *out == "" {
				return cli.UsageError("export: -o DRIVE is required")
			}
			if !slices.Contains(formats, *format) {
				return cli.UsageError("export: -format %s: want %s", *format, strings.Join(formats, ", "))
			}
			if *plan && *check {
				return cli.UsageError("export: -verify can't be used with -n")
			}
			return t.write(ctx, source.OrCurrent(args)[0], request{check: *check, drive: *out, force: *force, format: *format, plan: *plan})
		},
		Summary: "Bring a drive up to date with a library",
	}
}

type request struct {
	check  bool
	drive  string
	force  bool
	format string
	plan   bool
}

func (t tool) write(ctx context.Context, src string, r request) (err error) {
	if err := isFolder(r.drive); err != nil {
		return err
	}
	found, err := source.Resolve(ctx, []string{src})
	if err != nil {
		return err
	}
	db, err := found[0].Open(ctx)
	if err != nil {
		return err
	}
	defer func() { err = errors.CombineErrors(err, db.Close()) }()
	root, err := filepath.Abs(r.drive)
	if err != nil {
		return err
	}
	export, err := library.Load(ctx, db, found[0], filepath.Base(root))
	if err != nil {
		return err
	}
	for _, f := range export.Missing {
		fmt.Fprintf(t.err, "%s: no audio file, left out\n", f)
	}
	if export.Tracks == 0 {
		return errors.Newf("%s has no tracks to export", found[0].Library)
	}
	p, err := drive.NewPlan(ctx, root, export, drive.Options{Force: r.force, OneLibrary: r.format != "pdb", PDB: r.format != "onelibrary", Thorough: r.check})
	if err != nil {
		return err
	}
	if r.plan {
		for _, line := range p.List() {
			fmt.Fprintln(t.out, line)
		}
	}
	fmt.Fprintf(t.out, "%s: %d tracks, %d files to write (%s), %d to move, %d to remove, %d up to date\n",
		r.drive, export.Tracks, len(p.Copy)+len(p.Publish), drive.Size(p.Bytes()), len(p.Moves), len(p.Delete), p.Same)
	if export.Unanalyzed > 0 {
		fmt.Fprintf(t.out, "%d tracks have no analysis; players will analyze them when loaded\n", export.Unanalyzed)
	}
	t.kept(p.Kept())
	if r.plan {
		return nil
	}
	start := time.Now()
	show, done := t.progress()
	err = p.Run(ctx, show)
	done()
	if err != nil {
		return err
	}
	if !p.Empty() {
		fmt.Fprintf(t.out, "%s is ready to play (%s)\n", r.drive, time.Since(start).Round(time.Second/10))
	}
	if r.check {
		return t.readBack(ctx, r.drive)
	}
	return nil
}

func (t tool) kept(k drive.Kept) {
	if k.Histories+k.Tags > 0 {
		fmt.Fprintf(t.out, "%d play histories and %d My Tags are kept\n", k.Histories, k.Tags)
	}
	if k.Plays > 0 {
		fmt.Fprintf(t.out, "%d plays of tracks that are no longer in the library are left out of the histories\n", k.Plays)
	}
	for _, db := range k.Lost {
		fmt.Fprintf(t.err, "%s can't be read, so its play histories and My Tags are lost\n", db)
	}
}

// ! progress draws one line that updates itself, and nothing when the output isn't a terminal.
func (t tool) progress() (show drive.Progress, done func()) {
	const every = time.Second / 5
	f, ok := t.err.(*os.File)
	if !ok {
		return nil, func() {}
	}
	if st, err := f.Stat(); err != nil || st.Mode()&os.ModeCharDevice == 0 {
		return nil, func() {}
	}
	start, last := time.Now(), time.Time{}
	return func(n, total int64, file string) {
		if time.Since(last) < every {
			return
		}
		last = time.Now()
		rate := int64(float64(n) / max(time.Since(start).Seconds(), every.Seconds()))
		fmt.Fprintf(t.err, "\r\x1b[K%s of %s, %s/s  %.50s", drive.Size(n), drive.Size(total), drive.Size(rate), path.Base(file))
	}, func() { fmt.Fprint(t.err, "\r\x1b[K") }
}

func (t tool) readBack(ctx context.Context, root string) error {
	start := time.Now()
	show, done := t.progress()
	r, err := drive.Verify(ctx, root, show)
	done()
	for _, b := range r.Bad {
		fmt.Fprintln(t.err, b)
	}
	if err != nil {
		return err
	}
	if len(r.Bad) > 0 {
		return errors.Newf("%d of %d files on %s are wrong; export again to repair them", len(r.Bad), r.Files, root)
	}
	fmt.Fprintf(t.out, "%s: %d files (%s) read back, all correct (%s)\n", root, r.Files, drive.Size(r.Bytes), time.Since(start).Round(time.Second/10))
	return nil
}

func (t tool) verify() cli.Command {
	return cli.Command{
		About: `Read everything deadsync wrote to a drive back and compare it with what was written.
Only the list of what to repair changes. It takes about as long as reading the whole drive.`,
		Args:    "DRIVE",
		Flags:   cli.NewFlags("verify"),
		MaxArgs: 1,
		MinArgs: 1,
		Run: func(ctx context.Context, args []string) error {
			if err := isFolder(args[0]); err != nil {
				return err
			}
			return t.readBack(ctx, args[0])
		},
		Summary: "Check a drive that was exported before",
	}
}

func isFolder(path string) error {
	st, err := os.Stat(path)
	if err != nil {
		return err
	}
	if !st.IsDir() {
		return errors.Newf("%s is not a folder", path)
	}
	return nil
}
