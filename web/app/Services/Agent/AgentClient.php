<?php

namespace App\Services\Agent;

use GuzzleHttp\Psr7\Utils;
use Illuminate\Http\Client\ConnectionException;
use Illuminate\Http\Client\Factory;
use Illuminate\Http\Client\PendingRequest;

/**
 * Thin client for the Go host agent (JSON over a Unix socket).
 * Laravel never touches the host directly; everything goes through here.
 */
class AgentClient
{
    public function __construct(
        private readonly Factory $http,
        private readonly string $socket,
        private readonly int $timeout = 5,
    ) {}

    public function health(): array
    {
        return $this->get('/v1/health');
    }

    public function systemInfo(): array
    {
        return $this->get('/v1/system/info');
    }

    public function serviceStatus(string $name): array
    {
        return $this->get('/v1/services/'.rawurlencode($name));
    }

    public function metrics(): array
    {
        return $this->get('/v1/system/metrics');
    }

    /** @param  'cpu'|'mem'|'pid'|'name'  $sort */
    public function processes(string $sort = 'cpu', int $limit = 25): array
    {
        return $this->get('/v1/system/processes', ['sort' => $sort, 'limit' => $limit]);
    }

    /** @return list<array{name: string, active: string}> */
    public function services(): array
    {
        return $this->get('/v1/services');
    }

    /** Installed allowlisted units with state, uptime, memory and the actions their policy allows. */
    public function serviceDetails(): array
    {
        return $this->get('/v1/services/details');
    }

    /** start/stop/restart/reload; the agent tests the config first and confirms the new state. */
    public function serviceAction(string $name, string $action, bool $dryRun = false): array
    {
        return $this->post('/v1/services/action', ['name' => $name, 'action' => $action, 'dry_run' => $dryRun], 150);
    }

    /** @return list<string> raw journal lines; they are untrusted text, always escape on output */
    public function serviceLogs(string $name, int $lines = 100, ?int $priority = null, string $grep = ''): array
    {
        $query = ['lines' => $lines];
        if ($priority !== null) {
            $query['priority'] = $priority;
        }
        if ($grep !== '') {
            $query['grep'] = $grep;
        }

        // Cold journal reads can be slow; the agent allows 20s, so wait a little longer than that.
        return $this->get('/v1/services/'.rawurlencode($name).'/logs', $query, timeout: 25)['lines'] ?? [];
    }

    /** @return list<array<string, mixed>> sites the agent manages */
    public function domains(): array
    {
        return $this->get('/v1/domains');
    }

    /** Plans (dryRun) or creates a site. Creation runs a config test and reload: allow time. */
    public function createDomain(string $domain, string $systemUser, ?string $php = null, string $webDir = '', bool $dryRun = false, bool $blankPage = false): array
    {
        return $this->post('/v1/domains', ['domain' => $domain, 'user' => $systemUser, 'php' => $php ?? '', 'web_dir' => $webDir, 'dry_run' => $dryRun]
            + ($blankPage ? ['blank_page' => true] : []));
    }

    /** Sets the complete desired PHP version (null = static) and web directory of a site. */
    /** @param array{memory_mb?: int, upload_mb?: int, max_execution_sec?: int, max_children?: int}|null $phpSettings null keeps the current ones */
    /** Replaces a site's aliases (extra domains it serves, each with its www.). */
    public function setAliases(string $domain, array $aliases, bool $dryRun = false): array
    {
        // a certificate may be requested for the new names: allow for the CA
        return $this->post('/v1/domains/aliases', ['domain' => $domain, 'aliases' => array_values($aliases), 'dry_run' => $dryRun], $dryRun ? 60 : 360);
    }

    /**
     * Replaces a site's redirects, preferred host, protected folders and
     * error pages. Users' passwords are sent only when set ("" keeps one).
     *
     * @param  array{canonical?: string, redirects?: list<array{from: string, to: string, code: int, prefix: bool}>, protected?: list<array{path: string, realm: string, users: list<array{name: string, password?: string}>}>, error_pages?: array<string, string>}  $rules
     */
    public function setSiteRules(string $domain, array $rules): array
    {
        // empty PHP arrays would go as [], which the agent refuses where it wants an object
        $rules = array_filter($rules, fn ($v) => $v !== [] && $v !== '' && $v !== null);
        if (isset($rules['error_pages'])) {
            $rules['error_pages'] = (object) $rules['error_pages'];
        }

        return $this->post('/v1/domains/rules', ['domain' => $domain, 'rules' => (object) $rules], 120);
    }

    /** Lets Apache read a site's .htaccess files, or stops it. Only for administrators: callers check. */
    public function setHtaccess(string $domain, bool $on): array
    {
        return $this->post('/v1/domains/htaccess', ['domain' => $domain, 'on' => $on], 120);
    }

    /** @return array{domain: string, file: string, size: int, lines: list<string>, partial: bool} */
    public function siteLog(string $domain, string $file, int $lines = 200, string $grep = ''): array
    {
        return $this->get('/v1/sites/logs', ['domain' => $domain, 'file' => $file, 'lines' => $lines, 'grep' => $grep]);
    }

    /** Visitor statistics of the last $days days (today included), from the access logs. */
    public function siteStats(string $domain, int $days = 30): array
    {
        // the first report of a site reads its rotated logs: allow time
        return $this->get('/v1/sites/stats', ['domain' => $domain, 'days' => $days], 180);
    }

    public function updateDomain(string $domain, ?string $php, string $webDir = '', bool $dryRun = false, ?array $phpSettings = null): array
    {
        $body = ['domain' => $domain, 'php' => $php ?? '', 'web_dir' => $webDir, 'dry_run' => $dryRun];
        if ($phpSettings !== null) {
            $body['php_settings'] = array_map('intval', $phpSettings);
        }

        return $this->post('/v1/domains/update', $body);
    }

    /** @return array{versions: list<string>, extensions: array<string, list<string>>, defaults: array, default_max_children: int} */
    public function phpInfo(): array
    {
        return $this->get('/v1/php');
    }

    /** @return array{passwords_allowed: bool, accounts: list<array{user: string, enabled: bool, password_set: bool, keys: list<array>}>} */
    public function sftpAccounts(): array
    {
        return $this->get('/v1/sftp');
    }

    public function setSftpAccess(string $user, bool $enable, bool $dryRun = false): array
    {
        return $this->post('/v1/sftp/'.($enable ? 'enable' : 'disable'), ['user' => $user, 'dry_run' => $dryRun], 60);
    }

    /** Generates and sets a new SFTP login password; returned once. */
    public function resetSftpPassword(string $user): array
    {
        return $this->post('/v1/sftp/password', ['user' => $user], 30);
    }

    /** @param list<string> $add public key lines  @param list<string> $remove fingerprints */
    public function updateSftpKeys(string $user, array $add = [], array $remove = []): array
    {
        return $this->post('/v1/sftp/keys', ['user' => $user, 'add' => $add, 'remove' => $remove], 30);
    }

    /**
     * Enable/disable HTTPS for a site. $method: http-01 or dns-01 (Let's
     * Encrypt; issuing can take a minute or two; dns-01 needs the zone hosted
     * here and allows $wildcard) or upload ($cert and $key in PEM).
     */
    public function setHttps(string $domain, bool $enable, bool $hsts = false, bool $www = true, bool $dryRun = false,
        string $method = 'http-01', bool $wildcard = false, bool $mail = false, ?string $cert = null, ?string $key = null): array
    {
        $body = ['domain' => $domain, 'enable' => $enable, 'hsts' => $hsts, 'www' => $www, 'dry_run' => $dryRun,
            'method' => $method, 'wildcard' => $wildcard, 'mail' => $mail];
        if ($method === 'upload') {
            $body += ['cert' => (string) $cert, 'key' => (string) $key];
        }

        return $this->post('/v1/domains/https', $body, $dryRun ? 60 : 360);
    }

    /** @return list<string> installed PHP-FPM versions, oldest first */
    public function phpVersions(): array
    {
        return $this->get('/v1/php')['versions'] ?? [];
    }

    public function deleteDomain(string $domain, bool $removeUser = false, bool $dryRun = false): array
    {
        return $this->post('/v1/domains/delete', ['domain' => $domain, 'remove_user' => $removeUser, 'dry_run' => $dryRun]);
    }

    /** @return list<array{engine: string, version?: string, error?: string}> */
    public function databaseEngines(): array
    {
        return $this->get('/v1/databases/engines');
    }

    /** @return list<array{engine: string, name: string, owner: string, size_bytes?: int}> */
    public function databases(): array
    {
        return $this->get('/v1/databases');
    }

    /** Returns the login's password (generated by the agent) once, in 'password'. */
    public function createDatabase(string $engine, string $owner, string $name, bool $dryRun = false): array
    {
        return $this->post('/v1/databases', ['engine' => $engine, 'owner' => $owner, 'name' => $name, 'dry_run' => $dryRun]);
    }

    /** @param string $login empty = the database's main login */
    public function resetDatabasePassword(string $engine, string $name, string $login = ''): array
    {
        return $this->post('/v1/databases/password', ['engine' => $engine, 'name' => $name, 'login' => $login]);
    }

    public function createDatabaseLogin(string $engine, string $name, string $login, bool $readOnly, bool $dryRun = false): array
    {
        return $this->post('/v1/databases/logins', ['engine' => $engine, 'name' => $name, 'login' => $login, 'read_only' => $readOnly, 'dry_run' => $dryRun]);
    }

    public function deleteDatabaseLogin(string $engine, string $name, string $login): array
    {
        return $this->post('/v1/databases/logins/delete', ['engine' => $engine, 'name' => $name, 'login' => $login]);
    }

    /** @param list<string> $hosts IP addresses / IPv4 networks; [] = local only */
    public function setDatabaseHosts(string $engine, string $name, string $login, array $hosts, bool $dryRun = false): array
    {
        return $this->post('/v1/databases/hosts', ['engine' => $engine, 'name' => $name, 'login' => $login, 'hosts' => array_values($hosts), 'dry_run' => $dryRun]);
    }

    /** @return list<array{id: string, schedule: string, command: string, timeout_min: int, allow_overlap: bool, enabled: bool}> */
    public function cronJobs(string $user): array
    {
        return $this->get('/v1/cron', ['user' => $user])['jobs'] ?? [];
    }

    /** One folder of a hosting account's home ("/" is the home). */
    public function listFiles(string $user, string $path): array
    {
        return $this->get('/v1/files', ['user' => $user, 'path' => $path], 60);
    }

    public function statFile(string $user, string $path): array
    {
        return $this->get('/v1/files/stat', ['user' => $user, 'path' => $path], 60);
    }

    /**
     * A file's content for the editor, refused above $max bytes.
     *
     * @return array{content: string, mtime: int}
     */
    public function readFile(string $user, string $path, int $max): array
    {
        try {
            $response = $this->request()->timeout(120)->get('http://agent/v1/files/read', ['user' => $user, 'path' => $path, 'max' => $max]);
        } catch (ConnectionException $e) {
            throw new AgentException('Host agent unreachable: '.$e->getMessage(), 0, $e);
        }
        if ($response->failed()) {
            $json = $response->json() ?? [];
            throw new AgentException('Agent error on /v1/files/read: '.($json['error'] ?? 'HTTP '.$response->status()), $response->status(), body: is_array($json) ? $json : []);
        }

        return ['content' => $response->body(), 'mtime' => (int) $response->header('X-Mtime')];
    }

    /**
     * Creates or replaces a file; $content is a string or a stream
     * (uploads are streamed, never loaded whole). $expectMtime refuses the
     * save when the file changed since it was opened.
     */
    public function writeFile(string $user, string $path, mixed $content, bool $overwrite = false, ?int $expectMtime = null): array
    {
        $query = http_build_query(array_filter(['user' => $user, 'path' => $path, 'overwrite' => $overwrite ? '1' : null, 'expect_mtime' => $expectMtime], fn ($v) => $v !== null));
        $body = is_string($content) ? $content : Utils::streamFor($content);
        try {
            $response = $this->request()->timeout(self::LONG)->withBody($body, 'application/octet-stream')->post('http://agent/v1/files/write?'.$query);
        } catch (ConnectionException $e) {
            throw new AgentException('Host agent unreachable: '.$e->getMessage(), 0, $e);
        }
        if ($response->failed()) {
            $json = $response->json() ?? [];
            throw new AgentException('Agent error on /v1/files/write: '.($json['error'] ?? 'HTTP '.$response->status()), $response->status(), body: is_array($json) ? $json : []);
        }

        return $response->json() ?? [];
    }

    /** mkdir, rename, copy, delete, chmod, extract, compress. */
    public function fileOp(string $user, string $op, array $params = []): array
    {
        return $this->post('/v1/files/op', ['user' => $user, 'op' => $op] + $params, self::LONG);
    }

    /** Streams a file to $write; false if it broke off. */
    public function streamFile(string $user, string $path, callable $write): bool
    {
        return $this->streamRaw('http://agent/v1/files/read?'.http_build_query(['user' => $user, 'path' => $path]), $write);
    }

    /** Every account's limits and usage (or one account's). */
    public function limits(?string $user = null): array
    {
        return $this->get('/v1/limits'.($user !== null ? '?user='.rawurlencode($user) : ''));
    }

    /** custom=false returns the account to the defaults. */
    public function setLimits(string $user, bool $custom, array $limits, bool $dryRun = false): array
    {
        return $this->post('/v1/limits', ['user' => $user, 'custom' => $custom, 'limits' => self::limitFields($limits), 'dry_run' => $dryRun], 120);
    }

    public function setDefaultLimits(array $limits, bool $dryRun = false): array
    {
        return $this->post('/v1/limits/defaults', ['limits' => self::limitFields($limits), 'dry_run' => $dryRun], 300);
    }

    public function scanDiskUsage(): array
    {
        return $this->post('/v1/limits/scan', []);
    }

    private static function limitFields(array $l): array
    {
        return [
            'cpu_percent' => (int) ($l['cpu_percent'] ?? 0),
            'memory_mb' => (int) ($l['memory_mb'] ?? 0),
            'tasks' => (int) ($l['tasks'] ?? 0),
            'disk_mb' => (int) ($l['disk_mb'] ?? 0),
        ];
    }

    public function setCronJobs(string $user, array $jobs, bool $dryRun = false): array
    {
        return $this->post('/v1/cron', ['user' => $user, 'jobs' => array_values($jobs), 'dry_run' => $dryRun], 60);
    }

    /** A real delete dumps the database first, which can take long for big ones. */
    /**
     * Installs WordPress into a site's empty web folder, with a database
     * the panel created. Returns the admin password once.
     *
     * @param  array{name: string, user: string, password: string, host?: string}  $db
     * @return array{domain: string, version: string, url: string, admin_url: string, admin: string, password: string}
     */
    public function installWordPress(string $domain, string $title, string $admin, string $email, array $db): array
    {
        return $this->post('/v1/wordpress/install', ['domain' => $domain, 'title' => $title, 'admin' => $admin, 'email' => $email, 'db' => $db], 900);
    }

    /**
     * Runs SQL in a database as a temporary login with the database's own
     * rights (the database web UI).
     *
     * @return array{results: list<array{columns: list<string>, rows: list<list<string|null>>, truncated: bool, command?: string}>, duration_ms: int}
     */
    public function queryDatabase(string $engine, string $name, string $sql, int $maxRows = 500): array
    {
        return $this->post('/v1/databases/query', ['engine' => $engine, 'name' => $name, 'sql' => $sql, 'max_rows' => $maxRows], 90);
    }

    /** @return array{accounts: list<array{user: string, home: string, since: string}>} system users kept after their last site */
    public function keptAccounts(): array
    {
        return $this->get('/v1/accounts/kept');
    }

    /** Deletes a kept system user and its home directory (irreversible). */
    public function deleteKeptAccount(string $user, bool $dryRun = false): array
    {
        return $this->post('/v1/accounts/delete', ['user' => $user, 'dry_run' => $dryRun], 300);
    }

    public function deleteDatabase(string $engine, string $name, bool $dryRun = false): array
    {
        return $this->post('/v1/databases/delete', ['engine' => $engine, 'name' => $name, 'dry_run' => $dryRun], $dryRun ? 120 : 1900);
    }

    /** Complete backups of a site at a destination (local or s3), newest first. */
    public function backups(string $domain, string $destination): array
    {
        return $this->get('/v1/backups', ['domain' => $domain, 'destination' => $destination], 120)['backups'] ?? [];
    }

    /**
     * @param  list<array{engine: string, name: string}>|null  $databases  null = all the owner's databases
     */
    public function backup(string $domain, string $destination, int $keep, ?array $databases = null, bool $dryRun = false): array
    {
        return $this->post('/v1/backups', ['domain' => $domain, 'destination' => $destination, 'keep' => $keep,
            'databases' => $databases, 'dry_run' => $dryRun], $dryRun ? 120 : self::LONG);
    }

    /**
     * @param  list<array{engine: string, name: string}>  $databases
     * @param  bool  $mail  the mailboxes, their mail and the mail settings
     * @param  bool  $dns  the zones' records
     */
    public function restore(string $domain, string $id, string $destination, bool $files, array $databases, bool $dryRun = false, bool $mail = false, bool $dns = false): array
    {
        return $this->post('/v1/backups/restore', ['domain' => $domain, 'id' => $id, 'destination' => $destination,
            'files' => $files, 'databases' => $databases, 'mail' => $mail, 'dns' => $dns, 'dry_run' => $dryRun], self::LONG);
    }

    /**
     * Tests that a backup restores (the newest when $id is empty) without
     * touching the site: checksums, the files unpacked into a scratch
     * folder, each dump loaded into a scratch database.
     *
     * @return array{domain: string, destination: string, id: string, status: string, checks: list<array{item: string, ok: bool, detail: string}>, seconds: float}
     */
    public function verifyBackup(string $domain, string $destination, string $id = ''): array
    {
        return $this->post('/v1/backups/verify', ['domain' => $domain, 'destination' => $destination, 'id' => $id], self::LONG);
    }

    /**
     * Copies a site's files and databases over another site of the same
     * account (staging copies, step 28), the way a restore does.
     *
     * @param  list<array{engine: string, from: string, to: string}>  $databases
     * @param  list<array{from: string, to: string}>  $hosts  replaced in addresses in MySQL databases
     * @param  list<string>  $keepFiles  the target's own files (relative to its folder) that stay
     */
    public function copySite(string $from, string $to, bool $files, array $databases, array $hosts = [], array $keepFiles = [], bool $dryRun = false): array
    {
        return $this->post('/v1/backups/copy', ['from' => $from, 'to' => $to, 'files' => $files, 'databases' => $databases,
            'hosts' => $hosts, 'keep_files' => $keepFiles, 'dry_run' => $dryRun], $dryRun ? 120 : self::LONG);
    }

    public function deleteBackup(string $domain, string $id, string $destination): array
    {
        return $this->post('/v1/backups/delete', ['domain' => $domain, 'id' => $id, 'destination' => $destination], 600);
    }

    public function backupDestinations(): array
    {
        return $this->get('/v1/backups/destinations');
    }

    /** Saves (after the agent has tested it) or removes the S3 destination. */
    public function setBackupDestination(?array $s3, bool $remove = false): array
    {
        return $this->post('/v1/backups/destinations', $remove ? ['remove' => true] : ['s3' => $s3], 90);
    }

    /**
     * Streams one file of a backup to $write, chunk by chunk, without
     * holding it in memory or on disk. Returns false if the transfer broke
     * off (the agent aborts a failed stream).
     *
     * @param  callable(string): void  $write
     */
    public function streamBackupFile(string $domain, string $id, string $destination, string $file, callable $write): bool
    {
        return $this->streamRaw('http://agent/v1/backups/download?'.http_build_query(compact('domain', 'id', 'destination', 'file')), $write);
    }

    private function streamRaw(string $url, callable $write): bool
    {
        $ch = curl_init($url);
        $status = 0;
        curl_setopt_array($ch, [
            CURLOPT_UNIX_SOCKET_PATH => $this->socket,
            CURLOPT_TIMEOUT => self::LONG,
            CURLOPT_HEADERFUNCTION => function ($ch, string $h) use (&$status) {
                if (preg_match('#^HTTP/\S+ (\d{3})#', $h, $m)) {
                    $status = (int) $m[1];
                }

                return strlen($h);
            },
            CURLOPT_WRITEFUNCTION => function ($ch, string $data) use (&$status, $write) {
                if ($status === 200) {
                    $write($data);
                }

                return strlen($data);
            },
        ]);
        $ok = curl_exec($ch) && $status === 200;

        return $ok;
    }

    /** Backups and restores may run for hours; the agent bounds them at 6 h. */
    /** Virtualmin imports, the backups waiting in the incoming folder, and the folder. */
    public function imports(): array
    {
        return $this->get('/v1/imports', [], 60);
    }

    /** One import with its analysis, result and journal. */
    public function import(string $id): array
    {
        return $this->get('/v1/imports', ['id' => $id], 60);
    }

    /** Streams a Virtualmin backup to the agent; returns the new import. */
    public function uploadImport(string $name, mixed $stream): array
    {
        try {
            $response = $this->request()->timeout(self::LONG)->withBody(Utils::streamFor($stream), 'application/octet-stream')
                ->post('http://agent/v1/imports/upload?'.http_build_query(['name' => $name]));
        } catch (ConnectionException $e) {
            throw new AgentException('Host agent unreachable: '.$e->getMessage(), 0, $e);
        }
        if ($response->failed()) {
            $json = $response->json() ?? [];
            throw new AgentException('Agent error on /v1/imports/upload: '.($json['error'] ?? 'HTTP '.$response->status()), $response->status(), body: is_array($json) ? $json : []);
        }

        return $response->json() ?? [];
    }

    /** Takes a backup from the incoming folder into a new import. */
    public function adoptImport(string $name): array
    {
        return $this->post('/v1/imports/adopt', ['name' => $name], 600);
    }

    public function analyzeImport(string $id): array
    {
        return $this->post('/v1/imports/analyze', ['id' => $id], self::LONG);
    }

    /**
     * @param  list<array{virtualmin_user: string, user: string}>  $accounts
     * @param  list<array{domain: string, import: bool, php?: string, web_dir?: string, cert?: bool, aliases?: bool, mail?: bool, dns?: bool}>  $domains
     */
    public function applyImport(string $id, array $accounts, array $domains, bool $dryRun = false): array
    {
        return $this->post('/v1/imports/apply', ['id' => $id, 'accounts' => $accounts, 'domains' => $domains, 'dry_run' => $dryRun], self::LONG);
    }

    public function rollbackImport(string $id): array
    {
        return $this->post('/v1/imports/rollback', ['id' => $id], self::LONG);
    }

    public function deleteImport(string $id): array
    {
        return $this->post('/v1/imports/delete', ['id' => $id], 600);
    }

    // ---- DNS hosting (BIND) -------------------------------------------

    /** @return array{settings: array, configured: bool, zones: list<array{domain: string, user: string, dnssec: bool, serial: int, records: int}>, types: list<string>} */
    public function dnsOverview(): array
    {
        return $this->get('/v1/dns');
    }

    /** One zone: custom records, managed records (name servers, mail), name servers, DS records. */
    public function dnsZone(string $domain): array
    {
        return $this->get('/v1/dns/zone', ['domain' => $domain], 15);
    }

    public function createZone(string $domain, bool $dnssec = false, bool $dryRun = false): array
    {
        return $this->post('/v1/dns/zones', ['domain' => $domain, 'dnssec' => $dnssec, 'dry_run' => $dryRun], 60);
    }

    public function deleteZone(string $domain, bool $dryRun = false): array
    {
        return $this->post('/v1/dns/zones/delete', ['domain' => $domain, 'dry_run' => $dryRun], 60);
    }

    /** @param list<array<string, mixed>> $records the complete set of custom records (without id = new) */
    public function setZoneRecords(string $domain, array $records, bool $dryRun = false): array
    {
        return $this->post('/v1/dns/records', ['domain' => $domain, 'records' => array_values($records), 'dry_run' => $dryRun], 60);
    }

    public function setDnssec(string $domain, bool $enable, bool $dryRun = false): array
    {
        return $this->post('/v1/dns/dnssec', ['domain' => $domain, 'enable' => $enable, 'dry_run' => $dryRun], 60);
    }

    /** @param array{nameservers: list<array{host: string, ipv4?: string, ipv6?: string}>, ipv4: string, ipv6: string, secondaries: list<string>, hostmaster: string, ttl: int} $settings */
    public function setDnsSettings(array $settings, bool $dryRun = false): array
    {
        return $this->post('/v1/dns/settings', ['settings' => $settings, 'dry_run' => $dryRun], 120);
    }

    /** @return array{accounts: list<array{id: string, kind: string, name: string, access_key?: string, created_at: string}>} DNS provider accounts for DNS-01 (secrets are never returned) */
    public function dnsProviders(): array
    {
        return $this->get('/v1/dns/providers');
    }

    /** Stores a Cloudflare (token) or Route 53 (access_key, secret_key) account once the provider accepts it. */
    public function addDnsProvider(string $kind, string $name, array $secrets): array
    {
        return $this->post('/v1/dns/providers/add', ['kind' => $kind, 'name' => $name] + array_intersect_key($secrets, array_flip(['token', 'access_key', 'secret_key'])), 60);
    }

    public function removeDnsProvider(string $id): array
    {
        return $this->post('/v1/dns/providers/remove', ['id' => $id], 30);
    }

    /** @return array{domain: string, ok: bool, via?: string, error?: string} how a domain's DNS-01 challenge would be published */
    public function dnsRoute(string $domain): array
    {
        return $this->get('/v1/dns/route', ['domain' => $domain], 45);
    }

    // ---- firewall (nftables) and fail2ban -----------------------------

    /** @return array{settings: array{enabled: bool, rules: list<array>, blocked: list<string>}, managed: list<array{port: string, proto: string, why: string}>, live: bool, conflict?: string, pending: bool, token?: string, deadline?: string, fail2ban: array} */
    public function firewall(): array
    {
        return $this->get('/v1/firewall');
    }

    /**
     * Turning the firewall on or changing its rules is live at once and
     * rolled back by the agent unless confirmFirewall(token) follows.
     *
     * @param  array{enabled: bool, rules: list<array{port: string, proto: string, from?: list<string>, note?: string}>, blocked: list<string>}  $settings
     */
    public function applyFirewall(array $settings, bool $dryRun = false): array
    {
        return $this->post('/v1/firewall', ['settings' => $settings, 'dry_run' => $dryRun], 60);
    }

    public function confirmFirewall(string $token): array
    {
        return $this->post('/v1/firewall/confirm', ['token' => $token], 60);
    }

    /** @param  array{enabled: bool, max_retry: int, find_min: int, ban_min: int, ignore_ips: list<string>, escalating: bool}  $settings */
    public function setFail2ban(array $settings, bool $dryRun = false): array
    {
        return $this->post('/v1/firewall/fail2ban', ['settings' => $settings, 'dry_run' => $dryRun], 120);
    }

    public function unban(string $address): array
    {
        return $this->post('/v1/firewall/unban', ['address' => $address], 30);
    }

    // ---- mail (Postfix, Dovecot, OpenDKIM) ----------------------------

    /** @return array{setup: array{enabled: bool, hostname: string, cert_domain: string, size_limit_mb: int}, dovecot_version: string, domains: list<array{domain: string, user: string, mailboxes: int, aliases: int}>} */
    public function mailOverview(): array
    {
        return $this->get('/v1/mail');
    }

    /** One mail domain: mailboxes with usage, aliases, the DNS records it needs. */
    public function mailDomain(string $domain): array
    {
        return $this->get('/v1/mail/domain', ['domain' => $domain], 30);
    }

    /** @return list<array{name: string, ok: bool, detail: string}> public DNS as other mail servers see it */
    public function mailCheck(string $domain): array
    {
        return $this->get('/v1/mail/check', ['domain' => $domain], 30)['checks'] ?? [];
    }

    /**
     * @param  array{enabled: bool, greylisting: bool, junk_score: float, reject_score: float}|null  $spam  null keeps the current spam filtering
     */
    /** @param  array{enabled: bool, port: int}|null  $webmail  null keeps the current webmail setting */
    public function mailSetup(string $hostname, string $certDomain, int $sizeLimitMb, bool $dryRun = false, ?array $spam = null, ?bool $srs = null, ?array $webmail = null): array
    {
        $body = ['hostname' => $hostname, 'cert_domain' => $certDomain, 'size_limit_mb' => $sizeLimitMb, 'dry_run' => $dryRun];
        if ($spam !== null) {
            $body['spam'] = $spam;
        }
        if ($srs !== null) {
            $body['srs'] = $srs;
        }
        if ($webmail !== null) {
            $body['webmail'] = $webmail;
        }

        return $this->post('/v1/mail/setup', $body, 180);
    }

    /** @return list<array{user: string, limit: int, own: bool, sent: int}> limit -1: none, 0: may not send; sent -1: unknown */
    public function mailSending(): array
    {
        return $this->get('/v1/mail/sending', [], 15)['accounts'] ?? [];
    }

    /** @param  array<string, int>  $accounts  recipients per hour per hosting account (0 = may not send) */
    public function setMailLimits(int $defaultPerHour, array $accounts, bool $dryRun = false): array
    {
        return $this->post('/v1/mail/limits', ['default_per_hour' => $defaultPerHour, 'accounts' => (object) $accounts, 'dry_run' => $dryRun], 120);
    }

    /**
     * A mailbox's Sieve filters and vacation answer (replaced as a whole).
     *
     * @param  list<array{field: string, header?: string, match: string, value: string, action: string, target?: string}>  $filters
     * @param  array{enabled: bool, subject: string, body: string, start?: string, end?: string, days: int}|null  $vacation
     */
    public function setMailFilters(string $domain, string $local, array $filters, ?array $vacation, bool $dryRun = false): array
    {
        return $this->post('/v1/mail/filters', ['domain' => $domain, 'local' => $local, 'filters' => array_values($filters), 'vacation' => $vacation, 'dry_run' => $dryRun], 60);
    }

    public function mailTeardown(bool $dryRun = false): array
    {
        return $this->post('/v1/mail/teardown', ['dry_run' => $dryRun], 180);
    }

    public function enableMailDomain(string $domain, bool $dryRun = false): array
    {
        return $this->post('/v1/mail/domains', ['domain' => $domain, 'dry_run' => $dryRun], 60);
    }

    public function disableMailDomain(string $domain, bool $dryRun = false): array
    {
        return $this->post('/v1/mail/domains/delete', ['domain' => $domain, 'dry_run' => $dryRun], 60);
    }

    /** The mailbox's password (generated by the agent) is returned once, in 'password'. */
    public function createMailbox(string $domain, string $local, int $quotaMb, bool $dryRun = false): array
    {
        return $this->post('/v1/mail/mailboxes', ['domain' => $domain, 'local' => $local, 'quota_mb' => $quotaMb, 'dry_run' => $dryRun], 60);
    }

    public function updateMailbox(string $domain, string $local, int $quotaMb): array
    {
        return $this->post('/v1/mail/mailboxes/update', ['domain' => $domain, 'local' => $local, 'quota_mb' => $quotaMb], 60);
    }

    public function resetMailboxPassword(string $domain, string $local): array
    {
        return $this->post('/v1/mail/mailboxes/password', ['domain' => $domain, 'local' => $local], 60);
    }

    public function deleteMailbox(string $domain, string $local, bool $dryRun = false): array
    {
        return $this->post('/v1/mail/mailboxes/delete', ['domain' => $domain, 'local' => $local, 'dry_run' => $dryRun], 120);
    }

    /** @param list<array{local: string, to: list<string>}> $aliases the complete set ('*' = catch-all) */
    /** Mail for the site's aliases (the same addresses at each alias). */
    public function setMailAliasDomains(string $domain, bool $enabled, bool $dryRun = false): array
    {
        return $this->post('/v1/mail/alias-domains', ['domain' => $domain, 'enabled' => $enabled, 'dry_run' => $dryRun], 60);
    }

    public function setMailAliases(string $domain, array $aliases, bool $dryRun = false): array
    {
        return $this->post('/v1/mail/aliases', ['domain' => $domain, 'aliases' => array_values($aliases), 'dry_run' => $dryRun], 60);
    }

    /** A site's app processes (or an account's, or all), with their systemd state. */
    public function apps(?string $domain = null, ?string $user = null): array
    {
        return $this->get('/v1/apps', array_filter(['domain' => $domain, 'user' => $user]))['apps'] ?? [];
    }

    /**
     * Create or change an app (matched by domain and name). The agent starts
     * it and keeps the change only if it stays running.
     *
     * @param  array{domain: string, name: string, kind: string, command?: string, dir?: string, path?: string, env?: array<string, string>, memory_mb?: int, enabled?: bool}  $spec
     */
    public function setApp(array $spec, bool $dryRun = false): array
    {
        if (isset($spec['env']) && $spec['env'] === []) {
            $spec['env'] = (object) [];
        }

        return $this->post('/v1/apps', $spec + ['dry_run' => $dryRun], 180);
    }

    public function deleteApp(string $domain, string $name, bool $dryRun = false): array
    {
        return $this->post('/v1/apps/delete', ['domain' => $domain, 'name' => $name, 'dry_run' => $dryRun], 120);
    }

    /** start, stop or restart */
    public function appAction(string $domain, string $name, string $action): array
    {
        return $this->post('/v1/apps/action', ['domain' => $domain, 'name' => $name, 'action' => $action], 180);
    }

    /** @return list<string> */
    public function appLogs(string $domain, string $name, int $lines = 200): array
    {
        return $this->get('/v1/apps/logs', ['domain' => $domain, 'name' => $name, 'lines' => $lines], 30)['lines'] ?? [];
    }

    /** The panel's own address and certificate (503 when the agent does not serve it). */
    public function panel(): array
    {
        return $this->get('/v1/panel');
    }

    /** Get (or renew) the Let's Encrypt certificate for the panel's hostname now. */
    public function panelCertificate(): array
    {
        return $this->post('/v1/panel/certificate', [], 300);
    }

    // ---- updates ---------------------------------------------------------

    /** @return array{current: string, latest?: array{version: string, prerelease: bool, published: string, notes?: string, url?: string}, available: bool, settings: array{auto: bool, channel: string}, checked_at?: string, check_error?: string, last?: array{state: string, from: string, to: string, started: string, finished?: string, message?: string}, log: string} */
    public function updateStatus(): array
    {
        return $this->get('/v1/update');
    }

    public function checkForUpdate(): array
    {
        return $this->post('/v1/update/check', [], 120);
    }

    public function setUpdateSettings(bool $auto, string $channel): array
    {
        return $this->post('/v1/update/settings', ['auto' => $auto, 'channel' => $channel]);
    }

    /** Downloads and checks the release, then starts the installer; returns once it runs. */
    public function applyUpdate(?string $version = null): array
    {
        return $this->post('/v1/update/apply', ['version' => (string) $version], 900);
    }

    /** @return array{public_key: string, fingerprint: string} the site's deploy key, made on first use */
    public function deployKey(string $domain, bool $rotate = false): array
    {
        return $this->post('/v1/deploy/key', ['domain' => $domain, 'rotate' => $rotate], 120);
    }

    /** @return array{commit: string, host_keys?: list<string>} can the site read the branch? (pins the host keys) */
    public function deployCheck(string $domain, string $repo, string $branch): array
    {
        return $this->post('/v1/deploy/check', ['domain' => $domain, 'repo' => $repo, 'branch' => $branch], 200);
    }

    public function deployForgetHost(string $domain, string $repo): array
    {
        return $this->post('/v1/deploy/forget-host', ['domain' => $domain, 'repo' => $repo], 60);
    }

    /** Starts a deploy in the background; follow it with deployStatus. */
    public function deployStart(array $spec): array
    {
        return $this->post('/v1/deploy/start', $spec, 60);
    }

    /** @return array{run: array, log: string, next_offset: int} */
    public function deployStatus(string $domain, int $id, int $offset = 0): array
    {
        return $this->get('/v1/deploy/status', ['domain' => $domain, 'id' => (string) $id, 'offset' => (string) $offset], 15);
    }

    /** @return list<array{name: string, commit?: string, branch?: string, message?: string, created: string, current: bool}> */
    public function deployReleases(string $domain): array
    {
        return $this->get('/v1/deploy/releases', ['domain' => $domain], 60)['releases'] ?? [];
    }

    /** Makes an earlier release live (a rollback). */
    public function deployActivate(string $domain, string $release): array
    {
        return $this->post('/v1/deploy/activate', ['domain' => $domain, 'release' => $release], 150);
    }

    /** Turns deploys off: the live release becomes the real public_html again. */
    public function deployDisable(string $domain, bool $dryRun = false): array
    {
        return $this->post('/v1/deploy/disable', ['domain' => $domain, 'dry_run' => $dryRun], 1850);
    }

    private const LONG = 6 * 3600 + 300;

    private function post(string $path, array $body, int $timeout = 120): array
    {
        try {
            $request = $this->request()->timeout($timeout)->asJson();
            // an empty PHP array would be sent as [], which the agent refuses as an object
            $response = $body === []
                ? $request->withBody('{}', 'application/json')->post('http://agent'.$path)
                : $request->post('http://agent'.$path, $body);
        } catch (ConnectionException $e) {
            throw new AgentException('Host agent unreachable: '.$e->getMessage(), 0, $e);
        }

        if ($response->failed()) {
            $json = $response->json() ?? [];
            throw new AgentException("Agent error on {$path}: ".($json['error'] ?? 'HTTP '.$response->status()), $response->status(), body: is_array($json) ? $json : []);
        }

        return $response->json() ?? [];
    }

    private function get(string $path, array $query = [], ?int $timeout = null): array
    {
        try {
            $response = $this->request()->timeout($timeout ?? $this->timeout)->get('http://agent'.$path, $query);
        } catch (ConnectionException $e) {
            throw new AgentException('Host agent unreachable: '.$e->getMessage(), 0, $e);
        }

        if ($response->failed()) {
            $msg = $response->json('error') ?? 'HTTP '.$response->status();
            throw new AgentException("Agent error on {$path}: {$msg}", $response->status(), body: (array) ($response->json() ?? []));
        }

        return $response->json() ?? [];
    }

    private function request(): PendingRequest
    {
        return $this->http
            ->timeout($this->timeout)
            ->acceptJson()
            ->withOptions(['curl' => [CURLOPT_UNIX_SOCKET_PATH => $this->socket]]);
    }
}
