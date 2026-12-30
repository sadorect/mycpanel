<?php

namespace App\Models;

use App\Enums\DomainStatus;
use Illuminate\Database\Eloquent\Model;
use Illuminate\Database\Eloquent\Relations\BelongsTo;
use Illuminate\Database\Eloquent\Relations\HasOne;
use Illuminate\Support\Carbon;

/**
 * @property int $id
 * @property string $domain
 * @property int|null $owner_id
 * @property string $system_user
 * @property string|null $php_version
 * @property string $web_dir
 * @property bool $blank_page created with a blank page, not the default one
 * @property array|null $php_settings
 * @property bool $https
 * @property bool $hsts
 * @property Carbon|null $cert_expires_at
 * @property string|null $cert_error
 * @property string|null $cert_method http-01, dns-01 or upload
 * @property list<string>|null $cert_names
 * @property list<string>|null $aliases extra domains the site serves
 * @property DomainStatus $status
 * @property string|null $last_error
 */
class Domain extends Model
{
    // status and last_error are set only by the jobs, never mass-assigned from input.
    // php_version/web_dir describe what is live on the host: after creation
    // they change only when an UpdateDomain job succeeds.
    protected $fillable = ['domain', 'owner_id', 'system_user', 'php_version', 'web_dir', 'blank_page'];

    protected $attributes = ['status' => 'pending', 'web_dir' => '', 'blank_page' => false];

    protected function casts(): array
    {
        return ['status' => DomainStatus::class, 'php_settings' => 'array', 'blank_page' => 'boolean', 'https' => 'boolean', 'hsts' => 'boolean', 'cert_expires_at' => 'datetime', 'cert_names' => 'array', 'aliases' => 'array'];
    }

    /** Where the site's files are served from, as the owner sees it. */
    public function docRoot(): string
    {
        return '/home/'.$this->system_user.'/domains/'.$this->domain.'/public_html'.($this->web_dir !== '' ? '/'.$this->web_dir : '');
    }

    /** Whether the installed certificate covers host (exactly or by a wildcard one level up). */
    public function certCovers(string $host): bool
    {
        foreach ($this->cert_names ?? [] as $n) {
            if ($n === $host || (str_starts_with($n, '*.') && substr($n, 1) === strstr($host, '.'))) {
                return true;
            }
        }

        return false;
    }

    /** Uploaded certificates are not renewed by the server: their owner must replace them. */
    public function certUploaded(): bool
    {
        return $this->https && $this->cert_method === 'upload';
    }

    /** Days until the certificate expires (null without HTTPS). */
    public function certDaysLeft(): ?int
    {
        return $this->https && $this->cert_expires_at ? (int) floor(now()->diffInDays($this->cert_expires_at, false)) : null;
    }

    /** green / amber (renewal is overdue: under 14 days) / red (failing or expired). */
    public function certColor(): string
    {
        $days = $this->certDaysLeft();
        if ($this->cert_error || ($days !== null && $days < 7)) {
            return 'red';
        }

        $warn = $this->certUploaded() ? 30 : 14; // nobody renews an uploaded one but its owner

        return $days !== null && $days < $warn ? 'amber' : 'green';
    }

    public function owner(): BelongsTo
    {
        return $this->belongsTo(User::class, 'owner_id');
    }

    /** Set when the site is published from a Git repository. */
    public function deploy(): HasOne
    {
        return $this->hasOne(SiteDeploy::class);
    }
}
