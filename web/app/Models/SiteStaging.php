<?php

namespace App\Models;

use Illuminate\Database\Eloquent\Model;
use Illuminate\Database\Eloquent\Relations\BelongsTo;
use Illuminate\Support\Carbon;

/**
 * A staging copy of a site: another site of the same account
 * (staging.DOMAIN by default) with copies of the chosen databases, behind
 * a password. Its files and databases can be pushed back to the live site.
 *
 * @property int $id
 * @property int $domain_id the live site
 * @property int|null $staging_domain_id
 * @property int|null $owner_id
 * @property string $host
 * @property string $status creating|ready|pushing|deleting|failed
 * @property list<array{engine: string, live: string, staging: string}>|null $databases
 * @property list<string>|null $config_files
 * @property bool $dns_record a record for the copy was added to the live site's hosted zone
 * @property string|null $auth_user
 * @property string|null $auth_password
 * @property list<string>|null $notes
 * @property array|null $last_push
 * @property Carbon|null $pushed_at
 * @property string|null $error
 */
class SiteStaging extends Model
{
    protected $fillable = ['domain_id', 'owner_id', 'requested_by', 'host', 'databases'];

    protected $attributes = ['status' => 'creating'];

    protected $hidden = ['auth_password'];

    protected function casts(): array
    {
        return ['databases' => 'array', 'config_files' => 'array', 'dns_record' => 'boolean', 'auth_password' => 'encrypted',
            'notes' => 'array', 'last_push' => 'array', 'pushed_at' => 'datetime'];
    }

    public function domain(): BelongsTo
    {
        return $this->belongsTo(Domain::class);
    }

    public function stagingDomain(): BelongsTo
    {
        return $this->belongsTo(Domain::class, 'staging_domain_id');
    }

    public function owner(): BelongsTo
    {
        return $this->belongsTo(User::class, 'owner_id');
    }

    public function busy(): bool
    {
        return in_array($this->status, ['creating', 'pushing', 'deleting'], true);
    }
}
