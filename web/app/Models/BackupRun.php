<?php

namespace App\Models;

use Illuminate\Database\Eloquent\Model;
use Illuminate\Database\Eloquent\Relations\BelongsTo;

/**
 * One backup or restore, as queued from the panel. Status and results are
 * written only by the jobs.
 *
 * @property int $domain_id
 * @property string $kind backup or restore
 * @property string $destination
 * @property string $status queued, running, done, failed
 * @property string|null $backup_id
 * @property int|null $size_bytes
 * @property array|null $details
 * @property string|null $error
 */
class BackupRun extends Model
{
    protected $fillable = ['domain_id', 'schedule_id', 'user_id', 'kind', 'destination', 'backup_id', 'details'];

    protected function casts(): array
    {
        return ['details' => 'array', 'started_at' => 'datetime', 'finished_at' => 'datetime'];
    }

    public function domain(): BelongsTo
    {
        return $this->belongsTo(Domain::class);
    }

    public function user(): BelongsTo
    {
        return $this->belongsTo(User::class);
    }

    public function isActive(): bool
    {
        return in_array($this->status, ['queued', 'running'], true);
    }

    public function color(): string
    {
        return match ($this->status) {
            'done' => empty($this->details['warnings']) ? 'green' : 'amber',
            'failed' => 'red',
            default => 'zinc',
        };
    }
}
