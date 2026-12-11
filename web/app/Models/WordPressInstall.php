<?php

namespace App\Models;

use Illuminate\Database\Eloquent\Model;
use Illuminate\Database\Eloquent\Relations\BelongsTo;

/**
 * One WordPress install into a site. The admin password is kept encrypted
 * only until the site's owner has seen it once.
 *
 * @property int $id
 * @property int $domain_id
 * @property int|null $owner_id
 * @property string $status pending|running|done|failed
 * @property string $title
 * @property string $admin
 * @property string $email
 * @property string|null $database
 * @property string|null $url
 * @property string|null $version
 * @property string|null $password
 * @property string|null $error
 */
class WordPressInstall extends Model
{
    protected $table = 'wordpress_installs';

    protected $fillable = ['domain_id', 'owner_id', 'requested_by', 'title', 'admin', 'email'];

    protected $attributes = ['status' => 'pending'];

    protected $hidden = ['password'];

    protected function casts(): array
    {
        return ['password' => 'encrypted'];
    }

    public function domain(): BelongsTo
    {
        return $this->belongsTo(Domain::class);
    }

    public function owner(): BelongsTo
    {
        return $this->belongsTo(User::class, 'owner_id');
    }

    public function busy(): bool
    {
        return in_array($this->status, ['pending', 'running'], true);
    }
}
