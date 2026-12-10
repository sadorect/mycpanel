<?php

namespace App\Enums;

enum DomainStatus: string
{
    case Pending = 'pending';     // queued for creation
    case Active = 'active';
    case Failed = 'failed';       // creation failed; nothing was left on the host
    case Deleting = 'deleting';   // queued for removal

    public function color(): string
    {
        return match ($this) {
            self::Pending, self::Deleting => 'amber',
            self::Active => 'green',
            self::Failed => 'red',
        };
    }

    public function isBusy(): bool
    {
        return $this === self::Pending || $this === self::Deleting;
    }
}
