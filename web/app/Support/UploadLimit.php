<?php

namespace App\Support;

/**
 * What the panel can really accept in one upload: the configured limit
 * (FILES_MAX_UPLOAD_MB), capped by PHP's upload_max_filesize (per file)
 * and post_max_size (the whole request, all files of one upload together).
 * Files over PHP's limits are dropped by PHP before Laravel sees them, so
 * the browser checks these numbers before it starts.
 */
class UploadLimit
{
    private const SLACK = 64 * 1024; // the multipart envelope

    public static function iniBytes(string $v): int
    {
        $v = trim($v);
        if ($v === '' || $v === '-1' || $v === '0') {
            return PHP_INT_MAX; // no limit
        }
        $n = (int) $v;

        return match (strtolower(substr($v, -1))) {
            'g' => $n * 1024 ** 3,
            'm' => $n * 1024 ** 2,
            'k' => $n * 1024,
            default => $n,
        };
    }

    public static function configured(): int
    {
        return (int) config('mycpanel.files.max_upload_mb') * 1024 * 1024;
    }

    /** One request (all files of an upload together). */
    public static function request(): int
    {
        $post = self::iniBytes((string) ini_get('post_max_size'));

        return $post === PHP_INT_MAX ? PHP_INT_MAX : max(0, $post - self::SLACK);
    }

    /** One file. */
    public static function file(): int
    {
        return min(self::configured(), self::iniBytes((string) ini_get('upload_max_filesize')), self::request());
    }

    /** The largest file in whole MB, for labels and validation. */
    public static function fileMb(): int
    {
        return intdiv(self::file(), 1024 * 1024);
    }

    /** The largest file in KB, for Laravel's max: rule. */
    public static function fileKb(): int
    {
        return max(1, intdiv(min(self::file(), PHP_INT_MAX), 1024));
    }

    /** PHP's limits are below the configured one (an admin should raise them). */
    public static function phpLimitsTooLow(): bool
    {
        return self::file() < self::configured();
    }

    /** For admins: which php.ini settings to raise. */
    public static function phpNote(): string
    {
        $mb = (int) config('mycpanel.files.max_upload_mb');

        return __('PHP limits uploads to :n MB here (upload_max_filesize = :u, post_max_size = :p) while FILES_MAX_UPLOAD_MB is :c. Raise them in the panel\'s php.ini, e.g. upload_max_filesize = :cM and post_max_size = :pmM.', [
            'n' => self::fileMb(), 'u' => ini_get('upload_max_filesize'), 'p' => ini_get('post_max_size'), 'c' => $mb, 'pm' => $mb + 16,
        ]);
    }
}
