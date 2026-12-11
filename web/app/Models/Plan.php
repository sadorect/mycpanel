<?php

namespace App\Models;

use Illuminate\Database\Eloquent\Model;
use Illuminate\Database\Eloquent\Relations\HasMany;

/**
 * A hosting plan: what a customer may create, and optionally the resource
 * limits of their system accounts. A null maximum means no limit.
 *
 * @property int $id
 * @property string $name
 * @property string|null $description
 * @property int|null $max_sites
 * @property int|null $max_databases
 * @property int|null $max_mailboxes
 * @property int|null $max_mailbox_mb
 * @property int|null $max_cron_jobs
 * @property int|null $max_apps
 * @property array{cpu_percent: int, memory_mb: int, tasks: int, disk_mb: int}|null $limits
 */
class Plan extends Model
{
    /** What a plan counts: field => [label, unit]. */
    public const COUNTS = [
        'sites' => 'Sites',
        'databases' => 'Databases',
        'mailboxes' => 'Mailboxes',
        'cron_jobs' => 'Cron jobs',
        'apps' => 'Apps',
    ];

    public const LIMITS = ['cpu_percent' => 'CPU (% of one core)', 'memory_mb' => 'Memory (MB)', 'tasks' => 'Processes', 'disk_mb' => 'Disk (MB)'];

    protected $fillable = ['name', 'description', 'max_sites', 'max_databases', 'max_mailboxes', 'max_mailbox_mb', 'max_cron_jobs', 'max_apps', 'limits'];

    protected function casts(): array
    {
        return [
            'limits' => 'array',
            'max_sites' => 'integer', 'max_databases' => 'integer', 'max_mailboxes' => 'integer',
            'max_mailbox_mb' => 'integer', 'max_cron_jobs' => 'integer', 'max_apps' => 'integer',
        ];
    }

    public function users(): HasMany
    {
        return $this->hasMany(User::class);
    }

    public function max(string $what): ?int
    {
        return $this->getAttribute('max_'.$what);
    }
}
