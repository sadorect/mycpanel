<?php

namespace App\Services\Ai;

use RuntimeException;

/** A provider failed; $retry says whether trying again later may help. */
class AiException extends RuntimeException
{
    public function __construct(string $message, public bool $retry = false)
    {
        parent::__construct($message);
    }
}
