# WordPress

**WordPress** installs the current WordPress release into one of your
sites.

## Requirements

- The site runs PHP.
- Its web folder is empty, apart from the welcome page a new site gets.
- Your plan allows another database.

## Installing

Choose the site and enter the site title, the admin user name and the
admin e-mail address. The panel then:

1. creates a MySQL database for WordPress;
2. downloads WordPress from wordpress.org and checks it;
3. writes `wp-config.php` with fresh security keys, readable by your
   account only;
4. runs the WordPress installer with a random admin password.

When it is done, click **Show admin password**. It is shown **once**; copy it
and sign in at `/wp-admin`. If anything fails, the site gets its welcome
page back and the database is removed.

Keep WordPress and its plugins updated from its own dashboard.
