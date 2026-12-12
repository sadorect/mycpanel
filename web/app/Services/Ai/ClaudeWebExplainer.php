<?php

namespace App\Services\Ai;

use App\Models\PanelSetting;
use Illuminate\Http\Client\ConnectionException;
use Illuminate\Http\Client\PendingRequest;
use Illuminate\Http\Client\Response;
use Illuminate\Support\Facades\Http;

/**
 * Explains an error through a claude-web server's Jobs API: a job of the
 * profile "error_explain" is submitted, then asked about until it is done.
 *
 * Contract of the profile (input → output):
 *   {source: log|deploy|alert, text, context: {...}, instructions}
 *   → the same JSON as Ai::SCHEMA.
 */
class ClaudeWebExplainer
{
    public const PROFILE = 'error_explain';

    private function http(?string $url = null, ?string $key = null): PendingRequest
    {
        return Http::baseUrl(rtrim($url ?? (string) PanelSetting::get('ai.claude_web_url'), '/').'/api/v1')
            ->withToken($key ?? (string) PanelSetting::get('ai.claude_web_key'))->acceptJson()->timeout(30)->connectTimeout(10);
    }

    /** @param array<string, mixed> $context  @return string the job id */
    public function submit(string $idempotencyKey, string $source, string $text, array $context): string
    {
        $res = $this->send(fn () => $this->http()->post('/jobs', [
            'profile' => self::PROFILE,
            'idempotency_key' => $idempotencyKey,
            'input' => ['source' => $source, 'text' => $text, 'context' => $context],
        ]));

        return (string) ($res->json('job.id') ?? throw new AiException(__('claude-web did not return a job.')));
    }

    /** @return array{status: string, result?: array<string, mixed>, usage?: array<string, mixed>, error?: string} */
    public function poll(string $jobId): array
    {
        $job = $this->send(fn () => $this->http()->get('/jobs/'.rawurlencode($jobId)))->json('job') ?? [];
        $status = (string) ($job['status'] ?? '');
        if ($status === 'succeeded') {
            if (! is_array($job['result'] ?? null) || ! isset($job['result']['summary'])) {
                throw new AiException(__('claude-web\'s answer could not be read.'));
            }

            return ['status' => 'done', 'result' => AnthropicExplainer::clean($job['result']),
                'usage' => array_intersect_key((array) ($job['usage'] ?? []), array_flip(['cost_usd_estimate', 'input_tokens', 'output_tokens', 'duration_seconds', 'model']))];
        }
        if (in_array($status, ['failed', 'cancelled'], true)) {
            return ['status' => 'failed', 'error' => (string) ($job['error'] ?? $status)];
        }

        return ['status' => 'running'];
    }

    /** Checks the URL and key, and that the key may use the error_explain profile. */
    public function check(string $url, string $key): void
    {
        $profiles = $this->send(fn () => $this->http($url, $key)->get('/profiles'))->json('profiles') ?? [];
        $names = array_map(fn ($p) => is_array($p) ? ($p['name'] ?? '') : $p, $profiles);
        if (! in_array(self::PROFILE, $names, true)) {
            throw new AiException(__('The key works, but it may not use the profile ":p" (or the server does not have it yet).', ['p' => self::PROFILE]));
        }
    }

    private function send(callable $call): Response
    {
        try {
            $res = $call();
        } catch (ConnectionException $e) {
            throw new AiException(__('claude-web could not be reached.'), retry: true);
        }
        if ($res->successful()) {
            return $res;
        }
        $detail = $res->json('detail');
        $detail = is_string($detail) ? $detail : mb_substr($res->body(), 0, 300);
        throw match (true) {
            $res->status() === 401 => new AiException(__('claude-web refused the key (admin → AI assistance).')),
            $res->status() === 403 => new AiException(__('claude-web: :e', ['e' => $detail])),
            $res->status() === 429 => new AiException(__('claude-web: the key\'s daily budget is used up (:e).', ['e' => $detail])),
            $res->status() >= 500 => new AiException(__('claude-web answered :s.', ['s' => $res->status()]), retry: true),
            default => new AiException(__('claude-web answered :s: :e', ['s' => $res->status(), 'e' => $detail])),
        };
    }
}
