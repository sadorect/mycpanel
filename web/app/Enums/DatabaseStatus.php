<?php

namespace App\Enums;

// Creation is synchronous (the password must be shown at once), so a row
// only exists once the database does.
enum DatabaseStatus: string
{
    case Active = 'active';
    case Deleting = 'deleting';   // dump + drop queued

    public function color(): string
    {
        return $this === self::Active ? 'green' : 'amber';
    }
}
