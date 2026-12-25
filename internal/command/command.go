package command

import (
	"context"
	"io"
	"os"
	"slices"
	"strings"

	"github.com/DEADBA5E/CDB/cli"
	"github.com/DEADBA5E/CDB/source"
	"github.com/cockroachdb/errors"
)

var (
	errUnfinished = errors.New("not implemented yet")
	formats       = []string{"pdb", "onelibrary", "both"}
)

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
waveforms and artwork. Only what changed is written.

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

func (t tool) write(ctx context.Context, src string, r request) error {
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
	return errors.CombineErrors(errors.Wrap(errUnfinished, "export"), db.Close())
}

func (t tool) verify() cli.Command {
	return cli.Command{
		About: `Read everything deadsync wrote to a drive back and compare it with what was written.
Nothing is changed. It takes about as long as reading the whole drive.`,
		Args:    "DRIVE",
		Flags:   cli.NewFlags("verify"),
		MaxArgs: 1,
		MinArgs: 1,
		Run: func(_ context.Context, args []string) error {
			if err := isFolder(args[0]); err != nil {
				return err
			}
			return errors.Wrap(errUnfinished, "verify")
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
