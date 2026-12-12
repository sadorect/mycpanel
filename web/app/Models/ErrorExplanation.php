<?php

namespace App\Models;

use Illuminate\Database\Eloquent\Builder;
use Illuminate\Database\Eloquent\Model;
use Illuminate\Database\Eloquent\Prunable;
use Illuminate\Database\Eloquent\Relations\BelongsTo;

/**
 * One "Explain this error" request: the redacted text that was sent and
 * the answer. Kept 90 days.
 *
 * @property string $status queued|running|done|failed
 * @property array|null $result
 */
class ErrorExplanation extends Model
{
    use Prunable;

    protected $fillable = ['user_id', 'domain_id', 'source', 'title', 'input', 'context', 'redacted', 'hash'];

    protected $attributes = ['status' => 'queued'];

    protected function casts(): array
    {
        return ['context' => 'array', 'result' => 'array', 'usage' => 'array', 'cached' => 'boolean', 'finished_at' => 'datetime'];
    }

    public function user(): BelongsTo
    {
        return $this->belongsTo(User::class);
    }

    public function domain(): BelongsTo
    {
        return $this->belongsTo(Domain::class);
    }

    public function isActive(): bool
    {
        return in_array($this->status, ['queued', 'running'], true);
    }

    public function prunable(): Builder
    {
        return static::where('created_at', '<', now()->subDays(90));
    }
}
