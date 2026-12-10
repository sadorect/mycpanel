<?php

namespace App\Enums;

enum DomainStatus: string
{
    case Pending = 'pending';     // queued for creation
    case Active = 'active';
    case Failed = 'failed';       // creation failed; nothing was left on the host
    case Deleting = 'deleting';   // queued for removal
    case Updating = 'updating';   // settings change (e.g. PHP version) queued

    public function color(): string
    {
        return match ($this) {
            self::Pending, self::Deleting, self::Updating => 'amber',
            self::Active => 'green',
            self::Failed => 'red',
        };
    }

    public function isBusy(): bool
    {
        return in_array($this, [self::Pending, self::Deleting, self::Updating], true);
    }
}
