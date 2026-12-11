# Files

**Files** is a file manager for your account's home folder, the same view
SFTP gives you. Everything you do runs as your account, with its
permissions and disk quota, so files you create belong to you.

## What you can do

- **Browse** folders; click a file to open it.
- **Edit** text files up to 2 MB in the browser. If the file changed since
  you opened it (by SFTP, your site or another tab), saving tells you
  instead of overwriting the other change.
- **Upload** files (the size limit is shown on the upload dialog) and
  **download** files of any size.
- **Rename or move**, **copy**, and **delete** (folders with everything in
  them: this cannot be undone, but backups can bring files back).
- **Permissions**: three octal digits, such as `644` for files and `755`
  for folders.
- **Extract** `.zip` and `.tar.gz` archives, and **compress** a selection
  into a new `.zip` or `.tar.gz`. Extraction refuses archives that would
  write outside the chosen folder.

Long operations (extracting, compressing, copying or deleting a lot) run in
the background; the page shows when they are done.

Folders with more than 5000 entries show only the first 5000: use SFTP for
those.
