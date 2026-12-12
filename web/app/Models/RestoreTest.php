<?php

namespace App\Models;

use Illuminate\Database\Eloquent\Model;
use Illuminate\Database\Eloquent\Relations\BelongsTo;
use Illuminate\Support\Carbon;

/**
 * One restore test of a site's newest backup: restored into a scratch
 * folder and scratch databases on the server, checked and removed.
 *
 * @property int $id
 * @property int $domain_id
 * @property string $destination local or s3
 * @property string|null $backup_id
 * @property string $status queued|running|passed|failed|none
 * @property list<array{item: string, ok: bool, detail: string}>|null $checks
 * @property string|null $error
 * @property Carbon|null $finished_at
 */
class RestoreTest extends Model
{
    protected $fillable = ['domain_id', 'requested_by', 'destination'];

    protected $attributes = ['status' => 'queued'];

    protected function casts(): array
    {
        return ['checks' => 'array', 'finished_at' => 'datetime'];
    }

    public function domain(): BelongsTo
    {
        return $this->belongsTo(Domain::class);
    }

    public function isActive(): bool
    {
        return in_array($this->status, ['queued', 'running'], true);
    }

    public function color(): string
    {
        return match ($this->status) {
            'passed' => 'green',
            'failed' => 'red',
            'none' => 'zinc',
            default => 'blue',
        };
    }
}
