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

    public function metrics(): array
    {
        return $this->get('/v1/system/metrics');
    }

    /** @param  'cpu'|'mem'|'pid'|'name'  $sort */
    public function processes(string $sort = 'cpu', int $limit = 25): array
    {
        return $this->get('/v1/system/processes', ['sort' => $sort, 'limit' => $limit]);
    }

    /** @return list<array{name: string, active: string}> */
    public function services(): array
    {
        return $this->get('/v1/services');
    }

    /** @return list<string> raw journal lines; they are untrusted text, always escape on output */
    public function serviceLogs(string $name, int $lines = 100, ?int $priority = null, string $grep = ''): array
    {
        $query = ['lines' => $lines];
        if ($priority !== null) {
            $query['priority'] = $priority;
        }
        if ($grep !== '') {
            $query['grep'] = $grep;
        }

        // Cold journal reads can be slow; the agent allows 20s, so wait a little longer than that.
        return $this->get('/v1/services/'.rawurlencode($name).'/logs', $query, timeout: 25)['lines'] ?? [];
    }

    /** @return list<array<string, mixed>> sites the agent manages */
    public function domains(): array
    {
        return $this->get('/v1/domains');
    }

    /** Plans (dryRun) or creates a site. Creation runs a config test and reload: allow time. */
    public function createDomain(string $domain, string $systemUser, ?string $php = null, string $webDir = '', bool $dryRun = false): array
    {
        return $this->post('/v1/domains', ['domain' => $domain, 'user' => $systemUser, 'php' => $php ?? '', 'web_dir' => $webDir, 'dry_run' => $dryRun]);
    }

    /** Sets the complete desired PHP version (null = static) and web directory of a site. */
    public function updateDomain(string $domain, ?string $php, string $webDir = '', bool $dryRun = false): array
    {
        return $this->post('/v1/domains/update', ['domain' => $domain, 'php' => $php ?? '', 'web_dir' => $webDir, 'dry_run' => $dryRun]);
    }

    /** @return list<string> installed PHP-FPM versions, oldest first */
    public function phpVersions(): array
    {
        return $this->get('/v1/php')['versions'] ?? [];
    }

    public function deleteDomain(string $domain, bool $removeUser = false, bool $dryRun = false): array
    {
        return $this->post('/v1/domains/delete', ['domain' => $domain, 'remove_user' => $removeUser, 'dry_run' => $dryRun]);
    }

    private function post(string $path, array $body): array
    {
        try {
            $response = $this->request()->timeout(120)->asJson()->post('http://agent'.$path, $body);
        } catch (ConnectionException $e) {
            throw new AgentException('Host agent unreachable: '.$e->getMessage(), 0, $e);
        }

        if ($response->failed()) {
            $json = $response->json() ?? [];
            throw new AgentException("Agent error on {$path}: ".($json['error'] ?? 'HTTP '.$response->status()), $response->status(), body: is_array($json) ? $json : []);
        }

        return $response->json() ?? [];
    }

    private function get(string $path, array $query = [], ?int $timeout = null): array
    {
        try {
            $response = $this->request()->timeout($timeout ?? $this->timeout)->get('http://agent'.$path, $query);
        } catch (ConnectionException $e) {
            throw new AgentException('Host agent unreachable: '.$e->getMessage(), 0, $e);
        }

        if ($response->failed()) {
            $msg = $response->json('error') ?? 'HTTP '.$response->status();
            throw new AgentException("Agent error on {$path}: {$msg}", $response->status(), body: (array) ($response->json() ?? []));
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
