<?php

namespace App\Models;

use Illuminate\Database\Eloquent\Builder;
use Illuminate\Database\Eloquent\Model;
use Illuminate\Database\Eloquent\Prunable;
use Illuminate\Database\Eloquent\Relations\BelongsTo;

/**
 * A problem the panel noticed (a failed renewal or backup, a full disk, a
 * stopped service...). It stays open while the problem lasts and is
 * resolved when a later check no longer sees it.
 *
 * @property string $key
 * @property string $kind
 * @property string $severity warning|critical
 */
class Alert extends Model
{
    use Prunable;

    public const WARNING = 'warning';

    public const CRITICAL = 'critical';

    protected $guarded = ['id'];

    protected function casts(): array
    {
        return [
            'first_seen_at' => 'datetime',
            'last_seen_at' => 'datetime',
            'notified_at' => 'datetime',
            'resolved_at' => 'datetime',
        ];
    }

    public function owner(): BelongsTo
    {
        return $this->belongsTo(User::class, 'owner_id');
    }

    public function scopeOpen(Builder $q): Builder
    {
        return $q->whereNull('resolved_at');
    }

    public function prunable(): Builder
    {
        return static::whereNotNull('resolved_at')->where('resolved_at', '<', now()->subDays((int) config('mycpanel.alerts.retention_days', 90)));
    }

    public function isOpen(): bool
    {
        return $this->resolved_at === null;
    }
}
