<?php

namespace App\Support;

use Illuminate\Support\Carbon;
use Illuminate\Support\Facades\Cache;
use Illuminate\Support\Number;

/**
 * Turns an account entry of the agent's /v1/limits report into display
 * rows: used, limit, percent of limit and a color.
 */
class ResourceUsage
{
    /**
     * @param  array{user: string, limits: array, usage: array}  $account
     * @return list<array{key: string, label: string, used: string, limit: string, percent: ?int, color: string}>
     */
    public static function rows(array $account): array
    {
        $l = $account['limits'] ?? [];
        $u = $account['usage'] ?? [];
        $mb = 1024 * 1024;
        $cpu = self::cpuPercent($account['user'], (int) ($u['cpu_usec'] ?? 0));

        return [
            self::row('cpu', __('CPU'), $cpu === null ? '—' : $cpu.'%', $l['cpu_percent'] ?? 0, $cpu, fn ($v) => $v.'%'),
            self::row('memory', __('Memory'), Number::fileSize($u['memory_bytes'] ?? 0), $l['memory_mb'] ?? 0, ($u['memory_bytes'] ?? 0) / $mb, fn ($v) => Number::fileSize($v * $mb)),
            self::row('tasks', __('Processes'), (string) ($u['tasks'] ?? 0), $l['tasks'] ?? 0, $u['tasks'] ?? 0, fn ($v) => (string) $v),
            self::row('disk', __('Disk'), Number::fileSize($u['disk_bytes'] ?? 0), $l['disk_mb'] ?? 0, ($u['disk_bytes'] ?? 0) / $mb, fn ($v) => Number::fileSize($v * $mb)),
        ];
    }

    private static function row(string $key, string $label, string $used, int $limit, int|float|null $value, callable $fmt): array
    {
        $percent = $limit > 0 && $value !== null ? (int) min(100, round($value / $limit * 100)) : null;

        return [
            'key' => $key,
            'label' => $label,
            'used' => $used,
            'limit' => $limit > 0 ? $fmt($limit) : __('no limit'),
            'percent' => $percent,
            'color' => $percent === null ? 'zinc' : ($percent >= 90 ? 'red' : ($percent >= 75 ? 'amber' : 'green')),
        ];
    }

    /**
     * CPU use since the previous look at this account (the agent reports
     * total CPU time); null the first time. 100% is one full core.
     */
    public static function cpuPercent(string $user, int $usec): ?int
    {
        $key = 'limits.cpu.'.$user;
        $now = microtime(true);
        $prev = Cache::get($key);
        Cache::put($key, ['usec' => $usec, 'at' => $now], 3600);
        if (! is_array($prev) || $usec < $prev['usec'] || $now - $prev['at'] < 1) {
            return null;
        }

        return (int) round(($usec - $prev['usec']) / 1e6 / ($now - $prev['at']) * 100);
    }

    /** "measured 5 minutes ago" for scanned disk usage, null for quotas. */
    public static function diskNote(array $account): ?string
    {
        $u = $account['usage'] ?? [];
        if (($u['disk_source'] ?? '') !== 'scan') {
            return null;
        }

        return empty($u['disk_measured']) ? __('disk use not measured yet') : __('disk measured :ago', ['ago' => Carbon::parse($u['disk_measured'])->diffForHumans()]);
    }
}
