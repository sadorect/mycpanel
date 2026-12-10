<?php

namespace App\Models;

use App\Enums\DomainStatus;
use Illuminate\Database\Eloquent\Model;
use Illuminate\Database\Eloquent\Relations\BelongsTo;

/**
 * @property int $id
 * @property string $domain
 * @property int|null $owner_id
 * @property string $system_user
 * @property DomainStatus $status
 * @property string|null $last_error
 */
class Domain extends Model
{
    // status and last_error are set only by the jobs, never mass-assigned from input.
    protected $fillable = ['domain', 'owner_id', 'system_user'];

    protected $attributes = ['status' => 'pending'];

    protected function casts(): array
    {
        return ['status' => DomainStatus::class];
    }

    public function owner(): BelongsTo
    {
        return $this->belongsTo(User::class, 'owner_id');
    }
}
