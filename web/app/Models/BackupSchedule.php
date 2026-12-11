<?php

namespace App\Models;

use Carbon\CarbonInterface;
use Illuminate\Database\Eloquent\Model;
use Illuminate\Database\Eloquent\Relations\BelongsTo;
use Illuminate\Support\Carbon;

/**
 * @property int|null $domain_id null = every active site
 * @property string $destination local or s3
 * @property string $frequency daily or weekly
 * @property int $hour
 * @property int|null $weekday
 * @property int $keep
 * @property bool $include_databases
 * @property bool $enabled
 * @property Carbon|null $last_run_at
 */
class BackupSchedule extends Model
{
    protected $fillable = ['domain_id', 'destination', 'frequency', 'hour', 'weekday', 'keep', 'include_databases', 'enabled'];

    protected function casts(): array
    {
        return ['include_databases' => 'boolean', 'enabled' => 'boolean', 'last_run_at' => 'datetime', 'hour' => 'integer', 'weekday' => 'integer', 'keep' => 'integer'];
    }

    public function domain(): BelongsTo
    {
        return $this->belongsTo(Domain::class);
    }

    /** The most recent time this schedule should have run, at or before $now. */
    public function slotBefore(CarbonInterface $now): CarbonInterface
    {
        $slot = $now->copy()->setTime($this->hour, 0);
        if ($this->frequency === 'weekly') {
            $slot = $slot->subDays(($now->dayOfWeek - (int) $this->weekday + 7) % 7);
            if ($slot->gt($now)) {
                $slot = $slot->subWeek();
            }
        } elseif ($slot->gt($now)) {
            $slot = $slot->subDay();
        }

        return $slot;
    }

    public function isDue(CarbonInterface $now): bool
    {
        if (! $this->enabled) {
            return false;
        }
        $slot = $this->slotBefore($now);

        // never run before: start at the next slot, not straight away
        return $this->last_run_at ? $this->last_run_at->lt($slot) : $this->created_at->lt($slot);
    }

    public function describe(): string
    {
        $at = sprintf('%02d:00', $this->hour);

        return $this->frequency === 'weekly'
            ? __('Weekly on :day at :time', ['day' => Carbon::create()->startOfWeek(Carbon::SUNDAY)->addDays((int) $this->weekday)->dayName, 'time' => $at])
            : __('Daily at :time', ['time' => $at]);
    }
}
