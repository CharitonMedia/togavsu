# Moving a firm in

`/pasu/move-in` is the administrator's own bot bringing the records of an old program into Togavsu. The bot talks and asks. Plain code does the reading, the loading and the arithmetic.

- **Reading:** `internal/movein` takes the lists in any export (CSV, TSV, Excel, ZIP) with or without headings. There is no template for any program. It works out what each list and column is from the headings, the values, and how the columns add up, and it returns questions for the rest. `Question.About` is the only part the AI may see, and holds no value from the files.
- **Files:** `internal/core/move_in.go` keeps the export and the state of the move sealed under `DataDir/move-in`, outside the database, so that they outlast a take-out. They come in pieces of up to 8 MB.
- **The practice run:** a second core opens on an empty database beside the real one (`<name>_movein`), with no mail, no background work and no way out to the network, and the same load runs there. `core migrate` makes that database, since the app's own login can't. It is emptied after every run.
- **The load:** `move_in_load.go` sends each record through the API routes that the screens use, with a fixed idempotency key, and logs the id it got. A load that was cut off goes on from where it was, and nothing doubles. People, cases, documents and dates take one yes, and money takes another. Doc Tender leaves moved documents alone unless someone asks it to read one, and moved dates are not sent to a linked outside calendar.
- **The check:** every record is read back and compared with what was sent, and documents by their fingerprint. Trust is compared client by client, and with a second total when the files have one. Any difference stops the money.
- **Taking it out:** restores the backup that the load made first. The administrator types the backup passphrase, as for any restore.

Tests: `internal/movein` reads a made-up firm's exports in three styles, one with no headings (`madefirm`). `TestMoveIn` runs the whole move for each.
