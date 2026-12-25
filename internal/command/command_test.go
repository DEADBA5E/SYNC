package command

import (
	"bytes"
	"os"
	"path/filepath"
	"testing"

	"github.com/stretchr/testify/require"
)

func output(t *testing.T, args ...string) (code int, stdout, stderr string) {
	t.Helper()
	var out, err bytes.Buffer
	code = New(&out, &err).Run(t.Context(), args, &out, &err)
	return code, out.String(), err.String()
}

func TestUsage(t *testing.T) {
	drive := t.TempDir()
	file := filepath.Join(t.TempDir(), "file")
	require.NoError(t, os.WriteFile(file, nil, 0o644))
	t.Run("rejects", func(t *testing.T) {
		for _, tc := range []struct {
			args []string
			code int
			name string
			want string
		}{
			{args: []string{"export"}, code: 2, name: "no drive", want: "-o DRIVE is required"},
			{args: []string{"export", "-o", drive, "-format", "xml"}, code: 2, name: "format", want: "want pdb, onelibrary, both"},
			{args: []string{"export", "-o", drive, "-n", "-verify"}, code: 2, name: "plan and verify", want: "can't be used with -n"},
			{args: []string{"export", "-o", drive, "a", "b"}, code: 2, name: "two sources", want: "want [SRC]"},
			{args: []string{"export", "-o", file, drive}, code: 1, name: "drive is a file", want: "is not a folder"},
			{args: []string{"export", "-o", filepath.Join(drive, "gone"), drive}, code: 1, name: "drive is gone", want: "no such file"},
			{args: []string{"export", "-o", drive, t.TempDir()}, code: 1, name: "no library", want: "has no library yet"},
			{args: []string{"verify"}, code: 2, name: "verify nothing", want: "want DRIVE"},
			{args: []string{"verify", file}, code: 1, name: "verify a file", want: "is not a folder"},
		} {
			t.Run(tc.name, func(t *testing.T) {
				code, _, stderr := output(t, tc.args...)
				require.Equal(t, tc.code, code)
				require.Contains(t, stderr, tc.want)
			})
		}
	})
}
