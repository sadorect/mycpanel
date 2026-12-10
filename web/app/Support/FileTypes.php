<?php

namespace App\Support;

class FileTypes
{
    /** Archives the agent can extract. */
    public static function isArchive(string $name): bool
    {
        return (bool) preg_match('/\.(zip|tar|tar\.gz|tgz)$/i', $name);
    }
}
