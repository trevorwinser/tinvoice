# Restoring tinvoice

tinvoice keeps everything in its data folder (`/data` in the container; on
TrueNAS, the `tinvoice` dataset):

| Path | What |
|---|---|
| `tinvoice.db` (with `-wal` and `-shm` while running) | The database: clients, invoices, payments, settings, your account. |
| `uploads/` | Your logo. |
| `pdfs/` | The PDF of every finalized invoice, as it was issued. |
| `backups/` | Copies of the database tinvoice saves itself before an upgrade migrates it. |

There are two ways back: a **backup zip** downloaded from the app, or a
**TrueNAS snapshot** of the dataset. Snapshots are the main plan; the zip is
for keeping a copy somewhere else, or moving to a new machine.

## From a backup zip

**Settings → Export & backup → Download backup** saves
`tinvoice-backup-YYYY-MM-DD.zip`. It holds `tinvoice.db` (a consistent copy,
made while the app runs), `uploads/` and `pdfs/`.

1. **Stop the app** (TrueNAS: **Apps → tinvoice → Stop**). The database must
   not be open while you replace it.
2. **Keep the current data** in case you need it: snapshot the dataset, or
   move its contents into a folder elsewhere.
3. **Empty the data folder**, including `tinvoice.db-wal` and
   `tinvoice.db-shm`. A leftover `-wal` file from the old database would be
   applied to the restored one and damage it.
4. **Unzip the backup into the data folder**, so `tinvoice.db`, `uploads/` and
   `pdfs/` sit directly in it (not in a subfolder). From the TrueNAS shell:

   ```sh
   cd /mnt/<pool>/<path>/tinvoice        # the dataset's mountpoint
   unzip /path/to/tinvoice-backup-2026-12-16.zip
   chown -R 568:568 .                    # the container runs as the apps user
   ```

5. **Start the app**, sign in with the password from the time of the backup,
   and check the dashboard and a recent invoice.

Use an image version at least as new as the one that made the backup. A newer
version migrates the restored database on startup (saving a copy to
`backups/` first); an older one refuses to start on a newer database.

## From a TrueNAS snapshot

1. **Stop the app.**
2. **Datasets → tinvoice → Data Protection → Manage Snapshots**, pick the
   snapshot, and **Rollback**. Rolling back discards everything written after
   that snapshot, and any snapshots taken since.
   To get back a single file instead (an invoice PDF, say), browse the
   snapshot under `/mnt/<pool>/<path>/tinvoice/.zfs/snapshot/<name>/` from the
   shell and copy it out.
3. If the snapshot is from before an upgrade, set the app's image tag back to
   the version you were running then (**Apps → tinvoice → Edit**).
4. **Start the app.**

tinvoice uses SQLite in WAL mode, so a snapshot taken while the app was
running is crash-consistent: SQLite finishes or discards the last
transaction when it opens the database, and nothing else is needed.

## Moving to a new machine

Install tinvoice on the new machine as in the README, but don't create an
account: stop the app after the first start, then restore the backup zip as
above. Use the same `TZ` setting, since "today" and overdue depend on it.
