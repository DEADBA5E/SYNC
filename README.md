# SYNC

Writes your DJ library to a USB drive or SD card that Pioneer and AlphaTheta players read, without rekordbox.

> In development: `deadsync` checks its arguments but doesn't write drives yet.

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

1. **Plan.** Compare the library with what is already on the drive.
2. **Copy.** Write the audio, artwork and analysis files that are new or changed.
3. **Publish.** Replace the databases last, so a stopped export leaves the old library in place.
4. **Verify**, if asked. The drive is ready to play before this starts.

A drive can hold two databases, and players differ in which they read:

| Player | `export.pdb` | `exportLibrary.db` (OneLibrary) |
| --- | --- | --- |
| CDJ-3000, firmware 3.22 | Yes | No |
| CDJ-3000, firmware 3.64 | Only without a OneLibrary | Yes |
| OMNIS-DUO, firmware 1.23 | No | Yes |

`deadsync` writes both unless told otherwise.

## Development

```sh
go install tool     # god: checks, tests and reviews
god hooks install
god vet
god test
```

## License

[MIT](LICENSE)
