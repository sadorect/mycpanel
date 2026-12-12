<?php

namespace App\Models;

use Illuminate\Database\Eloquent\Model;
use Illuminate\Support\Facades\Cache;

/**
 * A setting admins change in the panel (Telegram bot, heartbeat URL),
 * stored encrypted. Read through get(), cached briefly.
 *
 * @property string $key
 * @property mixed $value
 */
class PanelSetting extends Model
{
    protected $primaryKey = 'key';

    public $incrementing = false;

    protected $keyType = 'string';

    protected $fillable = ['key', 'value'];

    protected function casts(): array
    {
        return ['value' => 'encrypted:array'];
    }

    public static function get(string $key, mixed $default = null): mixed
    {
        $all = Cache::remember('panel_settings', 60, fn () => self::all()->mapWithKeys(fn ($s) => [$s->key => $s->value['v'] ?? null])->all());

        return $all[$key] ?? $default;
    }

    public static function put(string $key, mixed $value): void
    {
        if ($value === null || $value === '') {
            self::whereKey($key)->delete();
        } else {
            self::updateOrCreate(['key' => $key], ['value' => ['v' => $value]]);
        }
        Cache::forget('panel_settings');
    }
}
