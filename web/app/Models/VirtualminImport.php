<?php

namespace App\Models;

use Illuminate\Database\Eloquent\Model;
use Illuminate\Database\Eloquent\Relations\BelongsTo;

/**
 * A Virtualmin backup being imported. The backup, its analysis and the
 * journal of what an apply did live on the agent (agent_id); this row
 * tracks the queued work and the panel rows the import created.
 *
 * @property int $id
 * @property string $agent_id
 * @property string $file
 * @property int $size_bytes
 * @property int|null $user_id
 * @property string $status
 * @property string|null $action
 * @property array|null $choices
 * @property array|null $plan
 * @property array|null $result
 * @property array|null $created
 * @property string|null $error
 */
class VirtualminImport extends Model
{
    public const BUSY = ['analyzing', 'previewing', 'applying', 'rolling_back'];

    protected $fillable = ['agent_id', 'file', 'size_bytes', 'user_id', 'status'];

    protected function casts(): array
    {
        return ['choices' => 'array', 'plan' => 'array', 'result' => 'array', 'created' => 'array'];
    }

    public function user(): BelongsTo
    {
        return $this->belongsTo(User::class);
    }

    public function isBusy(): bool
    {
        return in_array($this->status, self::BUSY, true);
    }

    public function color(): string
    {
        return match ($this->status) {
            'applied' => 'green',
            'analyzed' => 'blue',
            'failed', 'rollback_failed' => 'red',
            'rolled_back' => 'zinc',
            default => 'amber',
        };
    }
}
