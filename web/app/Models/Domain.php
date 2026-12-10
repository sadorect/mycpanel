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
 * @property string|null $php_version
 * @property string $web_dir
 * @property DomainStatus $status
 * @property string|null $last_error
 */
class Domain extends Model
{
    // status and last_error are set only by the jobs, never mass-assigned from input.
    // php_version/web_dir describe what is live on the host: after creation
    // they change only when an UpdateDomain job succeeds.
    protected $fillable = ['domain', 'owner_id', 'system_user', 'php_version', 'web_dir'];

    protected $attributes = ['status' => 'pending', 'web_dir' => ''];

    protected function casts(): array
    {
        return ['status' => DomainStatus::class];
    }

    /** Where the site's files are served from, as the owner sees it. */
    public function docRoot(): string
    {
        return '/home/'.$this->system_user.'/domains/'.$this->domain.'/public_html'.($this->web_dir !== '' ? '/'.$this->web_dir : '');
    }

    public function owner(): BelongsTo
    {
        return $this->belongsTo(User::class, 'owner_id');
    }
}
