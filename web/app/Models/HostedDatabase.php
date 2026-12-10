<?php

namespace App\Models;

use App\Enums\DatabaseStatus;
use Illuminate\Database\Eloquent\Model;
use Illuminate\Database\Eloquent\Relations\BelongsTo;

/**
 * A MySQL/MariaDB or PostgreSQL database plus its login of the same name.
 * Passwords are never stored: they are shown once on creation or reset.
 *
 * @property int $id
 * @property string $engine
 * @property string $name
 * @property int|null $owner_id
 * @property string $system_user
 * @property DatabaseStatus $status
 * @property string|null $last_error
 */
class HostedDatabase extends Model
{
    public const ENGINES = ['mysql' => 'MySQL / MariaDB', 'postgresql' => 'PostgreSQL'];

    protected $fillable = ['engine', 'name', 'owner_id', 'system_user'];

    protected $attributes = ['status' => 'active'];

    protected function casts(): array
    {
        return ['status' => DatabaseStatus::class];
    }

    public function owner(): BelongsTo
    {
        return $this->belongsTo(User::class, 'owner_id');
    }

    public function engineLabel(): string
    {
        return self::ENGINES[$this->engine] ?? $this->engine;
    }

    /** What a site needs in its config (.env / wp-config.php). */
    public function connection(): array
    {
        return $this->engine === 'mysql'
            ? ['host' => 'localhost', 'port' => 3306, 'database' => $this->name, 'username' => $this->name]
            : ['host' => 'localhost', 'port' => 5432, 'database' => $this->name, 'username' => $this->name];
    }
}
