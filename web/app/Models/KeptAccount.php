<?php

namespace App\Models;

use Illuminate\Database\Eloquent\Model;
use Illuminate\Database\Eloquent\Relations\BelongsTo;

/**
 * A system account whose last site was deleted while its files were kept.
 * It stays the owner's until an administrator deletes it or gives it a new
 * site of the same owner.
 */
class KeptAccount extends Model
{
    protected $fillable = ['system_user', 'owner_id'];

    public function owner(): BelongsTo
    {
        return $this->belongsTo(User::class, 'owner_id');
    }
}
