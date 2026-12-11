# Databases

An administrator creates databases (MySQL/MariaDB or PostgreSQL) for you.
Each database has a login of the same name, for example `shop_wp`, which
can use that database and no other. You find them on **My sites**.

## Connecting from your application

Use the details shown with the database: host, port, database name and
user. Applications on this server connect to `localhost`. The password is
shown once when the database is created; **Reset password** sets a new one
(update your application's configuration afterwards).

## Logins & remote access

**Logins & remote access** on a database lets you:

- add **extra logins**, either full access or **read only** (read-only
  logins can also read tables created later);
- allow **remote access** from specific IP addresses or networks, for
  example a reporting tool on another server. Access from anywhere is never
  allowed, and the server's firewall must let those addresses in too.

## Browsing and running SQL

**Open** on a database shows its tables in your browser:

- click a table to see its columns and page through its rows (50 at a
  time);
- type SQL in the box and **Run** it. Several statements may be separated
  by `;`. Each result shows at most 500 rows; a request may take up to 60
  seconds.

SQL runs with exactly the rights of the database's own login, the same as
your site: it can change everything in this database and nothing outside
it. There is no undo, so make a backup before large changes. The SQL you
run is recorded in the audit log.

## Deleting a database

Only administrators delete databases. A final dump is kept on the server
before a database is removed.
