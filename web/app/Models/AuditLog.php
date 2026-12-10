<?php

namespace App\Models;

use Illuminate\Database\Eloquent\Builder;
use Illuminate\Database\Eloquent\MassPrunable;
use Illuminate\Database\Eloquent\Model;
use Illuminate\Database\Eloquent\Relations\BelongsTo;
use LogicException;

/**
 * Append-only audit record. Updating or deleting a single entry through the
 * model is refused; old entries are removed only by `model:prune`, which uses
 * a mass query delete (MassPrunable) for the configured retention period.
 */
class AuditLog extends Model
{
    use MassPrunable;

    public const UPDATED_AT = null;

    protected $guarded = ['id'];

    protected function casts(): array
    {
        return ['metadata' => 'array', 'created_at' => 'datetime'];
    }

    protected static function booted(): void
    {
        static::updating(fn () => throw new LogicException('Audit log entries are immutable.'));
        static::deleting(fn () => throw new LogicException('Audit log entries cannot be deleted individually.'));
    }

    public function prunable(): Builder
    {
        return static::where('created_at', '<', now()->subDays((int) config('mycpanel.audit.retention_days')));
    }

    public function actor(): BelongsTo
    {
        return $this->belongsTo(User::class, 'actor_id');
    }

    public function subject(): BelongsTo
    {
        return $this->belongsTo(User::class, 'subject_id');
    }

    /** Failures and blocks are highlighted in the viewer. */
    public function isWarning(): bool
    {
        return (bool) preg_match('/failed|blocked|lockout|disabled|deleted|role_changed/', $this->event);
    }
}
