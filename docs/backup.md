# Backup and restore

Everything is in the data folder (default `./data`):

| File | What it is |
|---|---|
| `gwaihir.db` | The database: agents, events, runs, settings, encrypted credentials |
| `gwaihir.db-wal`, `gwaihir.db-shm` | Part of the database while the server runs |
| `secret.key` | The key for the credentials |
| `gwaihir.lock` | Keeps a second server off the folder |
| `gwaihir.db.v1`, `.v2`, … | The database as it was before an upgrade from that version |

## The database

```sh
gwaihir backup /path/to/gwaihir-backup.db
```

This makes a consistent copy while the server runs. It does not overwrite an
existing file. Do not copy `gwaihir.db` by hand while the server runs.

## The key file is separate

**The backup does not include `secret.key`.** Copy it yourself, once, and keep
it somewhere other than the database copies:

```sh
cp ./data/secret.key /another/safe/place/
```

Without the key, the stored credentials cannot be read and you have to enter
them again. With the key and a database copy, anyone can read them.

## A missing or wrong key

Gwaihir keeps a check value in the database, so it knows which key belongs to
it. With the key file of another data folder it does not start, and the
commands that open the folder stop too. The message says so.

Without any key file it starts, but the stored credentials and the mail password
cannot be used. If the old key is lost, start without a key file (move a wrong
one out of the folder), delete every credential on the Credentials screen,
remove the mail password in Settings, and enter them again. A password from
`GWAIHIR_MAIL_PASSWORD` hides the "remove" box, so unset it for that start if a
password was saved earlier. The first secret you save then makes a new key. Copy
it to a safe place.

## What the backup holds

The backup holds your events and any secrets written into agent options in
plain text. Protect it like the data itself.

## Restore

1. Stop the server.
2. Move the old data folder aside.
3. Make a new folder, copy the backup into it as `gwaihir.db`, and copy
   `secret.key` next to it. Both should be readable only by the user that runs
   Gwaihir, and owned by that user.
4. Start the server with `--data` set to that folder.

Do not keep `gwaihir.db-wal` or `gwaihir.db-shm` from another database next to
the restored file.

A restored server has the memory of the day of the backup, so agents can report
items again that they had already reported.

## In a container

The data is in the volume mounted on `/data`. Run the backup inside the
container and copy the file out, along with the key:

```sh
docker exec gwaihir /usr/local/bin/gwaihir backup /data/backup.db
docker cp gwaihir:/data/backup.db .
docker cp gwaihir:/data/secret.key .
```
