package library

import (
	"crypto/sha256"
	"encoding/hex"
	"fmt"
	"path"
	"strings"
	"unicode"
	"unicode/utf8"

	"golang.org/x/text/cases"
	"golang.org/x/text/unicode/norm"
)

const (
	contents = "Contents"
	maxExt   = 16
	maxPart  = 100
	maxPath  = 230
)

// ! A namer finds paths that FAT and exFAT accept and that differ in more than case. Tracks keep the
// ! folders they have in the library, so an edited tag never moves a file.
type namer struct {
	dirs  map[string]string
	files map[string]bool
}

func newNamer() *namer { return &namer{dirs: map[string]string{}, files: map[string]bool{}} }

// ! Fold is equal for two paths that a drive takes for the same file.
func Fold(p string) string { return norm.NFC.String(cases.Fold().String(norm.NFC.String(p))) }

func (n *namer) name(rel string) string {
	rel = strings.TrimPrefix(strings.TrimPrefix(path.Clean("/"+rel), "/"), contents+"/")
	parts := strings.Split(rel, "/")
	dir := contents
	for i, p := range parts[:len(parts)-1] {
		parts[i] = part(p, "")
	}
	base, ext := split(parts[len(parts)-1])
	base = part(base, ext)
	if full := path.Join(contents, path.Join(parts[:len(parts)-1]...), base+ext); len(full) > maxPath {
		parts, base = []string{"Long names", ""}, short(rel)
	}
	for _, p := range parts[:len(parts)-1] {
		dir = path.Join(dir, p)
		if spelled, ok := n.dirs[Fold(dir)]; ok {
			dir = spelled
		}
		n.dirs[Fold(dir)] = dir
	}
	out := path.Join(dir, base+ext)
	for i := 2; n.files[Fold(out)]; i++ {
		out = path.Join(dir, fmt.Sprintf("%s-%d%s", base, i, ext))
	}
	n.files[Fold(out)] = true
	return out
}

// ! analysis is the path of a track's analysis files without their extension. The names of folders are
// ! short hashes, so in a large library some hold the files of several tracks.
func (n *namer) analysis(dir string) string {
	for i := 0; ; i++ {
		out := fmt.Sprintf("%s/ANLZ%04X", dir, i)
		if !n.files[out] {
			n.files[out] = true
			return out
		}
	}
}

func short(s string) string {
	sum := sha256.Sum256([]byte(s))
	return hex.EncodeToString(sum[:8])
}

func allowed(s string) string {
	return strings.TrimSpace(strings.Map(func(r rune) rune {
		if unicode.IsControl(r) || strings.ContainsRune(`<>:"/\|?*`, r) || r == utf8.RuneError {
			return '_'
		}
		return r
	}, norm.NFC.String(s)))
}

// ! split takes a long extension for a part of the name, since it can only be a dot in a title.
func split(name string) (base, ext string) {
	raw := path.Ext(name)
	ext = strings.TrimRight(allowed(raw), ". ")
	if len(ext) > maxExt {
		return name, ""
	}
	return strings.TrimSuffix(name, raw), ext
}

func part(s, ext string) string {
	s = allowed(s)
	if ext == "" {
		s = strings.TrimRight(s, ". ")
	}
	device, _, _ := strings.Cut(strings.ToUpper(s), ".")
	if len(device) == 4 && strings.ContainsAny(device[3:], "123456789") {
		device = device[:3] + "1"
	}
	switch device {
	case "AUX", "COM1", "CON", "LPT1", "NUL", "PRN":
		s = "_" + s
	case "":
		s = "_" + s
	}
	if limit := maxPart - len(ext); len(s) > limit {
		tail := "~" + short(s)[:8]
		cut := limit - len(tail)
		for !utf8.RuneStart(s[cut]) {
			cut--
		}
		s = strings.TrimSpace(s[:cut]) + tail
	}
	return s
}
