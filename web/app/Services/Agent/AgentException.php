<?php

namespace App\Services\Agent;

use RuntimeException;
use Throwable;

class AgentException extends RuntimeException
{
    /** @param  array<string, mixed>  $body  the agent's JSON error body, if any */
    public function __construct(string $message, int $code = 0, ?Throwable $previous = null, public readonly array $body = [])
    {
        parent::__construct($message, $code, $previous);
    }

    /** 4xx: the request itself is wrong or conflicts; retrying will not help. */
    public function isPermanent(): bool
    {
        return $this->code >= 400 && $this->code < 500;
    }

    /** Human-readable explanation for admins, including a config test's output. */
    public function detail(): string
    {
        $parts = array_filter([
            $this->body['error'] ?? $this->getMessage(),
            $this->body['output'] ?? null,
            $this->body['detail'] ?? null,
            ! empty($this->body['journal']) ? "Last log lines:\n".implode("\n", (array) $this->body['journal']) : null,
            ! empty($this->body['rollback_incomplete']) ? 'WARNING: rollback was incomplete; check the server.' : null,
        ]);

        return implode("\n", $parts);
    }
}
