# SYNC

Writes your DJ library to a USB drive or SD card that Pioneer and AlphaTheta players read, without rekordbox.

> In development: exports load on emulated players, but haven't been tried on real ones yet. Keep a copy of a drive you need.

## Motivation

Players read rekordbox's own files from a drive: a database, analysis files for each track, and the audio. rekordbox is the usual way to make them, and it is a desktop app that a script or a server can't use. SYNC makes the same files from an open [CDB](https://github.com/DEADBA5E/CDB) library.

## How it works

```sh
go install github.com/DEADBA5E/SYNC/cmd/deadsync@latest

deadsync export -o /Volumes/USB ~/Music          # write what changed
deadsync export -n -o /Volumes/USB ~/Music       # only show what would change
deadsync export -verify -o /Volumes/USB ~/Music  # then read it all back
deadsync verify /Volumes/USB                     # check a drive later
```

Make a `.cdb` library with [deadbea7](https://github.com/DEADBA5E/BEA7): `deadbea7 analyze ~/Music`.

1. **Plan.** Compare the library with the receipt that the last export left on the drive, `PIONEER/deadsync.db`, a SQLite file. The receipt is trusted, so files are only looked at when they are about to change. With `-verify`, every file is looked at.
2. **Copy.** Write the audio, artwork and analysis files that are new or changed. Tracks keep the folders they have in the library, so editing a tag never copies audio again, and a renamed folder is only moved. On a Mac, no `._` files are left beside what it writes.
3. **Publish.** Replace the databases last. A stopped export leaves the old library in place, and the next one carries on from there. If the drive is too full to hold old and new files together, the old ones go first.
4. **Verify**, if asked. Read every file back and compare it with what was copied. The drive is ready to play before this starts. The next export repairs what is wrong.

`deadsync` doesn't replace a library or files that it didn't write unless told to with `-force`.

Play histories and My Tags on the drive are kept, also when `-force` replaces a rekordbox library. They follow tracks that were moved or renumbered. Plays of tracks that are no longer in the library are left out. Each database keeps its own histories, since a player only adds to the one it reads, and `-format` doesn't remove a database that has any without `-force`. Hot cue banks, and cues saved on a player, aren't kept when their files are replaced.

A drive can hold two databases, and players differ in which they read:

| Player | `export.pdb` | `exportLibrary.db` (OneLibrary) |
| --- | --- | --- |
| CDJ-3000, firmware 3.22 | Yes | No |
| CDJ-3000, firmware 3.30 | Only without a OneLibrary | Yes |
| OMNIS-DUO, firmware 1.23 and 2.00 | No | Yes |

`deadsync` writes both unless told otherwise.

## Development

```sh
go install tool     # god: checks, tests and reviews
god hooks install
god vet
god test
```

`god test -short` is fast and needs nothing else. `TestPlayers` is slow: it loads an exported track on the players' own firmware. It needs a checkout of [cdj-nxs2-qemu](https://github.com/DEADBA5E/cdj-nxs2-qemu) with the `cdj3000v322`, `cdj3000v330`, `omnisduo` and `omnisduov123` firmware installed there or in `CDJ_ROOT`, and skips without it:

```sh
CDJ_EMULATOR=~/src/cdj-nxs2-qemu god test
```

Add `SYNC_SCREENS=DIR` to keep each player's screen.

On a Mac, this times new exports to a FAT32 disk image:

```sh
go test ./internal/command -run '^$' -bench Export
```

## License

[MIT](LICENSE)
