<?php

namespace App\Models;

use Illuminate\Database\Eloquent\Model;
use Illuminate\Database\Eloquent\Relations\BelongsTo;
use Illuminate\Support\Str;

/**
 * A site published from a Git repository: what to fetch and how to build
 * it. The agent keeps the releases, the deploy key and the pinned host keys
 * in the site's folder; this is the panel's copy of the settings.
 *
 * @property int $id
 * @property int $domain_id
 * @property string $repo
 * @property string $branch
 * @property string|null $build_script
 * @property list<string>|null $shared
 * @property int $keep_releases
 * @property int $build_timeout
 * @property string|null $health_path
 * @property bool $auto_deploy
 * @property string $hook_id
 * @property string $webhook_secret
 * @property string|null $public_key
 * @property string|null $key_fingerprint
 * @property list<string>|null $host_keys
 */
class SiteDeploy extends Model
{
    public const PRESETS = [
        'laravel' => [
            'script' => "composer install --no-dev --prefer-dist --optimize-autoloader --no-interaction\nphp artisan migrate --force\nphp artisan optimize",
            'shared' => ['.env', 'storage/'],
            'health' => '/up',
        ],
        'node' => [
            'script' => "npm ci\nnpm run build",
            'shared' => ['.env'],
            'health' => '/',
        ],
        'static' => ['script' => '', 'shared' => [], 'health' => '/'],
    ];

    protected $fillable = ['domain_id', 'repo', 'branch', 'build_script', 'shared', 'keep_releases', 'build_timeout', 'health_path', 'auto_deploy'];

    protected $hidden = ['webhook_secret'];

    protected function casts(): array
    {
        return [
            'shared' => 'array',
            'host_keys' => 'array',
            'auto_deploy' => 'boolean',
            'webhook_secret' => 'encrypted',
        ];
    }

    protected static function booted(): void
    {
        static::creating(function (SiteDeploy $d) {
            $d->hook_id ??= Str::random(32);
            $d->webhook_secret ??= Str::random(40);
        });
    }

    public function domain(): BelongsTo
    {
        return $this->belongsTo(Domain::class);
    }

    /** The repository address without a password or token in it. */
    public static function displayRepo(string $repo): string
    {
        return preg_replace('#^(https://)[^/@]+@#', '$1', $repo);
    }

    public function webhookUrl(): string
    {
        return route('deploy.webhook', $this->hook_id);
    }

    /** The settings the agent needs for one run. */
    public function spec(Deployment $run): array
    {
        return [
            'domain' => $this->domain->domain,
            'id' => (string) $run->id,
            'repo' => $this->repo,
            'branch' => $run->branch,
            'commit' => $run->trigger === 'redeploy' ? (string) $run->commit : '',
            'script' => (string) $this->build_script,
            'shared' => array_values($this->shared ?? []),
            'keep' => $this->keep_releases,
            'build_timeout' => $this->build_timeout,
            'health_path' => (string) $this->health_path,
        ];
    }
}
