# Export move records from v2v for an audit or a removal

Save the records of one move, several moves or every move as one `.tar.gz` file, check the file and keep it before you remove the control VSI.

![Export saves the move records to a file before you remove v2vd. v2v export asks v2vd for the records of one, several or all moves. The command saves them in one .tar.gz file with a manifest; keep it before you remove the control server.](images/export-records.drawio.svg)

[Download the editable diagram](images/export-records.drawio.svg). Bold labels show what this page covers and grey labels show the context. Each number on an arrow matches a line of the key.

Key to the diagram:

1. v2v export asks v2vd for the records of one, several or all moves
2. The command saves them in one .tar.gz file with a manifest; keep it before you remove the control server

The records of every move are on the control VSI's data volume, under the `moves` folder of the data directory. They are lost when that volume is deleted. An export copies them into one file that you keep.

## Terms used in this page

- **Export:** one `.tar.gz` file. Each move has a folder named by its id, holding `record.json`, `summary.txt` and the logs `log`, `convert.log` and `io.log` that the move has. The last file is `manifest.json`.
- **Manifest:** `manifest.json`. It names the tool's version, the export time, the number of moves, the source name of each move (`moveList`; a record made before sources were named shows `(before several sources)`), a SHA-256 checksum and the size of every other file, and the folders it could not read.

## Before you begin

- `V2V_URL` and a login set in the command line you use, or `--local` on the control VSI. [Settings](settings.md) lists them.
- The ids of the moves you want, if you do not want every move. `v2v move status <id>` shows a move; the id is also the name of its folder.

## Step 1: Export the moves

Every move:

```sh
v2v move export
```

One or several moves:

```sh
v2v move export <id> <id> --output records.tar.gz
```

The moves from one source (`v2v sources list` names them):

```sh
v2v move export --source london-vc
```

With ids and `--source` together, the export holds the named moves that are from that source; an unknown id still stops it. `v2v move list --source <name>` shows the same moves, and its SOURCE column names each move's source (`-` for a record made before sources were named). A record made before sources were named counts as from the source its plan means now, with `--local` as well as through `v2vd`.

The file is named `v2v-records-<UTC time>.tar.gz`, or `v2v-record-<id>-<UTC time>.tar.gz` for one id, in the current folder, unless `--output` names another file. `v2v` refuses to overwrite a file that exists, and removes a file it could not finish. The output counts the moves:

```text
saved 3 moves to v2v-records-20261126T083005Z.tar.gz (85629 bytes)
```

With `--local`, `v2v` reads the data directory itself, and it must know the secret values to hide. On the control VSI, run it as root, which can read both the data directory and v2vd's settings file `/etc/v2vd.env`: `sudo v2v --local --data-dir /var/lib/v2vd move export`. `v2v` reads that file by default; `--env-file <file>` names another. `v2v` hides the values of both the environment and the file. It refuses with `cli-export-settings-unreadable` when the file exists but cannot be read, or when a file named with `--env-file` is missing. If the environment and the file hold no secret value, it refuses with `cli-export-no-secrets`. In every refusal it writes no file, because the records could quote a secret that nothing would then hide. Do not run it as the `v2vd` user: that user cannot read the settings file. The file is owned by the user who ran the command. Without `--local`, `v2vd` makes the archive and sends it. The same archive is `GET /api/v1/moves/export`, with one `id` query parameter for each move and, to limit it to one source, `source=<name>`.

An unknown id stops the export before anything is written, with the error `move-not-found`. A move that is still running can be exported; its record and log are copied as they stand.

## Step 2: Check what the file holds

```sh
tar -tzf records.tar.gz
tar -xzOf records.tar.gz manifest.json
```

Compare a file's checksum with its entry in `manifest.json`, for example `tar -xzOf records.tar.gz <id>/record.json | shasum -a 256`. `summary.txt` is plain text: the source (its name and address, for example `vSphere VM web01 (source london-vc, https://vc-london.example.com/sdk, vm-12)`; an old record shows `source: (before several sources)` with the vCenter address), mode, who started the move, the times in UTC, the failed step and its error code, the measured and predicted stop, each step with its duration, each copy pass, each resource the move made and its state, and the warnings and notes. For a move onto a bare metal server it also holds the target, the server, the profile, the image and licence, the hourly price, the server-hours and estimated cost, the drive each disk went to, the network card driver step and its packages, whether the run from RAM needed its retry, whether the server restarted during the copy, the console file, the login prompt and driver load seen at confirm, and the time a kept failed server is deleted. The manifest's `moveList` entry for such a move repeats these facts under `bareMetal`, with `target` set to `bare-metal`.

The export has no secret in it. Each file passes the same filter that `v2vd` applies to its answers: the vCenter password, the VBR password, the IBM Cloud API key and the login in `GOVC_URL` are replaced by `****`, in the forms they take in a URL, in JSON and in a quoted error. The filter knows only the values that are set now; text written under a password that you have since changed is not filtered, so check an export for the old value. The worker's private key, the ticket token, the request files and half-written files are never read.

A single move's record as JSON also comes from `v2v move status <id> -o json`.

## Next steps

- [Find out why a move failed in v2v and what to do next](failed-move.md) reads the failed step and error code that `summary.txt` repeats.
- [Look up the environment settings of v2vd and the v2v command](settings.md)
