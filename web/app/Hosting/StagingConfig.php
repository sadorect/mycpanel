<?php

namespace App\Hosting;

use App\Models\HostedDatabase;

/**
 * What a staging copy changes in the copied site's own config: the
 * database settings of wp-config.php and Laravel-style .env files point at
 * the copy's databases, and the site's addresses at the copy's host.
 * Nothing else is touched; other config is the owner's to adjust.
 */
final class StagingConfig
{
    public const FILES = ['wp-config.php', '.env'];

    /**
     * Config files to look at, relative to the site folder: in the web
     * folder, in public_html and beside it (wp-config.php may sit one level
     * above WordPress).
     *
     * @return list<string>
     */
    public static function candidates(string $webDir): array
    {
        $bases = array_values(array_unique(['public_html'.($webDir !== '' ? '/'.$webDir : ''), 'public_html', '']));
        $out = [];
        foreach ($bases as $b) {
            foreach (self::FILES as $f) {
                $out[] = ltrim($b.'/'.$f, '/');
            }
        }

        return $out;
    }

    /** SYSUSER_name_stg (a digit added while taken), at most 32 characters. */
    public static function databaseName(string $live): string
    {
        for ($n = 1; ; $n++) {
            $suffix = '_stg'.($n > 1 ? $n : '');
            $name = substr($live, 0, 32 - strlen($suffix)).$suffix;
            if (! HostedDatabase::where('name', $name)->exists()) {
                return $name;
            }
        }
    }

    /**
     * The database a config file uses, or null.
     */
    public static function databaseOf(string $file, string $content): ?string
    {
        if (str_ends_with($file, '.env')) {
            return self::envValues($content)['DB_DATABASE'] ?? null;
        }

        return self::wpValues($content)['DB_NAME'] ?? null;
    }

    /**
     * Rewrites a config file for the copy.
     *
     * @param  array<string, array{name: string, password: string}>  $databases  live name => the copy's database (its login has the same name)
     * @param  array<string, string>  $hosts  live host => the copy's host
     * @return string|null the new content, or null when nothing changes
     */
    public static function rewrite(string $file, string $content, array $databases, array $hosts): ?string
    {
        $out = str_ends_with($file, '.env') ? self::rewriteEnv($content, $databases) : self::rewriteWp($content, $databases);
        $out = self::replaceHosts($out, $hosts);

        return $out === $content ? null : $out;
    }

    /** @return array<string, string> DB_NAME, DB_USER, DB_PASSWORD as written */
    private static function wpValues(string $content): array
    {
        preg_match_all(self::WP_RE, $content, $m, PREG_SET_ORDER);
        $out = [];
        foreach ($m as $x) {
            $out['DB_'.$x[3]] ??= stripcslashes($x[5]);
        }

        return $out;
    }

    private const WP_RE = '/(define\s*\(\s*([\'"])DB_(NAME|USER|PASSWORD)\2\s*,\s*)([\'"])((?:\\\\.|(?!\4)[^\\\\])*)\4/';

    private static function rewriteWp(string $content, array $databases): string
    {
        $db = $databases[self::wpValues($content)['DB_NAME'] ?? ''] ?? null;
        if (! $db) {
            return $content;
        }

        // names and generated passwords are letters, digits and _: safe in either quote
        return preg_replace_callback(self::WP_RE, fn ($x) => $x[1].$x[4].($x[3] === 'PASSWORD' ? $db['password'] : $db['name']).$x[4], $content);
    }

    private const ENV_RE = '/^(\s*(?:export\s+)?)(DB_DATABASE|DB_USERNAME|DB_PASSWORD)(\s*=\s*)(.*)$/m';

    /** @return array<string, string> */
    private static function envValues(string $content): array
    {
        preg_match_all(self::ENV_RE, $content, $m, PREG_SET_ORDER);
        $out = [];
        foreach ($m as $x) {
            $v = trim(preg_replace('/\s+#.*$/', '', $x[4]));
            if (strlen($v) >= 2 && ($v[0] === '"' || $v[0] === "'") && $v[-1] === $v[0]) {
                $v = substr($v, 1, -1);
            }
            $out[$x[2]] = $v;
        }

        return $out;
    }

    private static function rewriteEnv(string $content, array $databases): string
    {
        $db = $databases[self::envValues($content)['DB_DATABASE'] ?? ''] ?? null;
        if (! $db) {
            return $content;
        }

        return preg_replace_callback(self::ENV_RE, fn ($x) => $x[1].$x[2].$x[3].($x[2] === 'DB_PASSWORD' ? $db['password'] : $db['name']), $content);
    }

    /**
     * Replaces hosts where they start an address (//HOST, also JSON's
     * \/\/HOST), not inside longer host names or e-mail addresses: the same
     * rule the agent applies to databases.
     *
     * @param  array<string, string>  $hosts
     */
    public static function replaceHosts(string $s, array $hosts): string
    {
        foreach ($hosts as $from => $to) {
            $s = preg_replace('#(//|\\\\/\\\\/)'.preg_quote($from, '#').'(?![A-Za-z0-9._-])#', '${1}'.$to, $s);
        }

        return $s;
    }
}
