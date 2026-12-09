<?php

namespace App\Services\Agent;

use Illuminate\Http\Client\ConnectionException;
use Illuminate\Http\Client\Factory;
use Illuminate\Http\Client\PendingRequest;

/**
 * Thin client for the Go host agent (JSON over a Unix socket).
 * Laravel never touches the host directly; everything goes through here.
 */
class AgentClient
{
    public function __construct(
        private readonly Factory $http,
        private readonly string $socket,
        private readonly int $timeout = 5,
    ) {
    }

    public function health(): array
    {
        return $this->get('/v1/health');
    }

    public function systemInfo(): array
    {
        return $this->get('/v1/system/info');
    }

    public function serviceStatus(string $name): array
    {
        return $this->get('/v1/services/'.rawurlencode($name));
    }

    private function get(string $path): array
    {
        try {
            $response = $this->request()->get('http://agent'.$path);
        } catch (ConnectionException $e) {
            throw new AgentException('Host agent unreachable: '.$e->getMessage(), 0, $e);
        }

        if ($response->failed()) {
            $msg = $response->json('error') ?? 'HTTP '.$response->status();
            throw new AgentException("Agent error on {$path}: {$msg}", $response->status());
        }

        return $response->json() ?? [];
    }

    private function request(): PendingRequest
    {
        return $this->http
            ->timeout($this->timeout)
            ->acceptJson()
            ->withOptions(['curl' => [CURLOPT_UNIX_SOCKET_PATH => $this->socket]]);
    }
}
