<?php

namespace App\Models;

use Illuminate\Database\Eloquent\Model;
use Illuminate\Database\Eloquent\Relations\BelongsTo;

/**
 * One deploy of a site. The agent runs it in the background and keeps its
 * log; the RunDeployment job copies the outcome here.
 *
 * @property int $id
 * @property int $domain_id
 * @property int|null $requested_by
 * @property string $trigger manual|webhook|api|redeploy
 * @property string $status queued|running|succeeded|failed|interrupted
 * @property string $branch
 * @property string|null $commit
 * @property string|null $message
 * @property string|null $release
 * @property string|null $previous
 * @property bool $rolled_back
 * @property string|null $error
 * @property list<string>|null $warnings
 */
class Deployment extends Model
{
    protected $fillable = ['domain_id', 'requested_by', 'trigger', 'branch', 'commit'];

    protected $attributes = ['status' => 'queued'];

    protected function casts(): array
    {
        return [
            'warnings' => 'array',
            'rolled_back' => 'boolean',
            'started_at' => 'datetime',
            'finished_at' => 'datetime',
        ];
    }

    public function domain(): BelongsTo
    {
        return $this->belongsTo(Domain::class);
    }

    public function requester(): BelongsTo
    {
        return $this->belongsTo(User::class, 'requested_by');
    }

    public function isActive(): bool
    {
        return in_array($this->status, ['queued', 'running'], true);
    }
}
