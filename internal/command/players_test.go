package command

import (
	"cmp"
	"flag"
	"fmt"
	"image"
	"image/color"
	"image/draw"
	"image/png"
	"os"
	"os/exec"
	"path/filepath"
	"testing"

	"github.com/DEADBA5E/CDB/cdbtest"
	"github.com/stretchr/testify/require"
)

const (
	browseCDJ = "wait 1; click 873 176; wait 2.5; click 44 300; wait 3; click 600 216; wait 1.8; click 1178 216; wait 10"
	browseDuo = "wait 1; click 362 363; wait 2.5; click 608 200; wait 1.5; click 850 264; wait 2.5; click 173 388; wait 2.5; click 700 243; wait 1.5; ctl 2 79 5 1; wait .4; ctl 2 79 5 0; wait 12"
)

var update = flag.Bool("update", false, "save what the players show as what they should show")

func load(t *testing.T, file string) image.Image {
	t.Helper()
	f, err := os.Open(file)
	require.NoError(t, err)
	defer f.Close()
	img, err := png.Decode(f)
	require.NoError(t, err)
	return img
}

func count(img image.Image, r image.Rectangle, like func(c color.RGBA) bool) (n int) {
	for y := r.Min.Y; y < r.Max.Y; y++ {
		for x := r.Min.X; x < r.Max.X; x++ {
			if like(color.RGBAModel.Convert(img.At(x, y)).(color.RGBA)) {
				n++
			}
		}
	}
	return n
}

func differs(a, b image.Image) (n int) {
	const tolerance = 24
	apart := func(x, y uint8) bool { return max(x, y)-min(x, y) > tolerance }
	size := a.Bounds()
	for y := range size.Dy() {
		for x := range size.Dx() {
			p := color.RGBAModel.Convert(a.At(size.Min.X+x, size.Min.Y+y)).(color.RGBA)
			q := color.RGBAModel.Convert(b.At(b.Bounds().Min.X+x, b.Bounds().Min.Y+y)).(color.RGBA)
			if apart(p.R, q.R) || apart(p.G, q.G) || apart(p.B, q.B) {
				n++
			}
		}
	}
	return n
}

// ! TestPlayers loads an exported track on the players' own firmware. It needs a checkout of
// ! github.com/DEADBA5E/cdj-nxs2-qemu, named by CDJ_EMULATOR, with their firmware installed in it or in CDJ_ROOT.
func TestPlayers(t *testing.T) {
	if testing.Short() {
		t.Skip("boots four players")
	}
	emulator := os.Getenv("CDJ_EMULATOR")
	if emulator == "" {
		t.Skip("CDJ_EMULATOR doesn't name an emulator checkout")
	}
	root, python := cmp.Or(os.Getenv("CDJ_ROOT"), emulator), cmp.Or(os.Getenv("CDJ_TOOLS_PYTHON"), filepath.Join(emulator, ".venv/bin/python"))
	music, stick := t.TempDir(), t.TempDir()
	require.NoError(t, os.WriteFile(filepath.Join(music, "Click 120.wav"), cdbtest.Click(cdbtest.Seconds), 0o644))
	db, err := cdbtest.Library(t.Context(), music)
	require.NoError(t, err)
	require.NoError(t, db.Close())
	code, _, stderr := output(t, "export", "-verify", "-o", stick, music)
	require.Zero(t, code, stderr)
	t.Run("load", func(t *testing.T) {
		for i, tc := range []struct {
			cues  image.Rectangle
			idle  int
			model string
			name  string
			story string
			title image.Rectangle
			wave  image.Rectangle
		}{
			{cues: image.Rect(120, 625, 1160, 646), idle: 28, model: "cdj3000v322", name: "PDB on CDJ-3000 3.22", story: browseCDJ, title: image.Rect(100, 44, 890, 128), wave: image.Rect(120, 660, 1160, 712)},
			{cues: image.Rect(120, 625, 1160, 646), idle: 28, model: "cdj3000v330", name: "OneLibrary on CDJ-3000 3.30", story: browseCDJ, title: image.Rect(100, 44, 890, 128), wave: image.Rect(120, 660, 1160, 712)},
			{cues: image.Rect(128, 626, 530, 644), idle: 26, model: "omnisduov123", name: "OneLibrary on OMNIS-DUO 1.23", story: browseDuo, title: image.Rect(132, 526, 540, 552), wave: image.Rect(138, 646, 512, 684)},
			{cues: image.Rect(128, 626, 530, 644), idle: 26, model: "omnisduo", name: "OneLibrary on OMNIS-DUO 2.00", story: browseDuo, title: image.Rect(132, 526, 540, 552), wave: image.Rect(138, 646, 512, 684)},
		} {
			t.Run(tc.name, func(t *testing.T) {
				t.Parallel()
				if _, err := os.Stat(filepath.Join(root, "extract", tc.model)); err != nil {
					t.Skipf("no firmware for %s", tc.model)
				}
				const firstPort = 7400
				img, frames := filepath.Join(t.TempDir(), "stick.img"), t.TempDir()
				run := func(env []string, name string, args ...string) {
					t.Helper()
					cmd := exec.CommandContext(t.Context(), name, args...)
					cmd.Dir, cmd.Env = emulator, append(os.Environ(), env...)
					out, err := cmd.CombinedOutput()
					require.NoError(t, err, "%s", out)
				}
				run(nil, python, "scripts/media/make_usb_image.py", stick, img, "64")
				run([]string{
					"CDJ_MCU=0", fmt.Sprintf("CDJ_VM_PANEL_PORT=%d", firstPort+10*i+1), fmt.Sprintf("CDJ_VM_QMP_PORT=%d", firstPort+10*i), "MEDIA_IMG_SRC=" + img, "NOSOUND=0",
				}, "bash", "scripts/media/film.sh", "--model", tc.model, "--out", frames, "--fps", "1", "--idle-s", fmt.Sprint(tc.idle), "--play-s", "1", "--story", tc.story)
				shots, err := filepath.Glob(filepath.Join(frames, "frame-*.png"))
				require.NoError(t, err)
				require.NotEmpty(t, shots)
				screen := load(t, shots[len(shots)-1])
				title := image.NewRGBA(image.Rect(0, 0, tc.title.Dx(), tc.title.Dy()))
				draw.Draw(title, title.Bounds(), screen, tc.title.Min, draw.Src)
				golden := filepath.Join("testdata", "players", tc.model+".png")
				if *update {
					require.NoError(t, os.MkdirAll(filepath.Dir(golden), 0o755))
					f, err := os.Create(golden)
					require.NoError(t, err)
					require.NoError(t, png.Encode(f, title))
					require.NoError(t, f.Close())
				}
				if dir := os.Getenv("SYNC_SCREENS"); dir != "" {
					b, err := os.ReadFile(shots[len(shots)-1])
					require.NoError(t, err)
					require.NoError(t, os.WriteFile(filepath.Join(dir, tc.model+".png"), b, 0o644))
				}
				const cueBox, fewDots = 100, 40
				green := count(screen, tc.cues, func(c color.RGBA) bool { return c.G > 200 && c.R < 80 && c.B < 80 })
				blue := count(screen, tc.wave, func(c color.RGBA) bool { return c.B > 90 && c.B > c.R+40 })
				t.Logf("%d green and %d blue dots", green, blue)
				require.Greater(t, green, 3*cueBox, "hot cues")
				require.Greater(t, blue, 1000, "waveform")
				require.Less(t, differs(title, load(t, golden)), fewDots, "title")
			})
		}
	})
}
