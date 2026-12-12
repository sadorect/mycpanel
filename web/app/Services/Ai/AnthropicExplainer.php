<?php

namespace App\Services\Ai;

use Anthropic\Client;
use Anthropic\Core\Exceptions\APIConnectionException;
use Anthropic\Core\Exceptions\APIStatusException;
use Anthropic\Core\Exceptions\AuthenticationException;
use Anthropic\Core\Exceptions\BadRequestException;
use Anthropic\Core\Exceptions\InternalServerException;
use Anthropic\Core\Exceptions\PermissionDeniedException;
use Anthropic\Core\Exceptions\RateLimitException;
use App\Models\PanelSetting;
use GuzzleHttp\Client as GuzzleClient;
use Psr\Http\Client\ClientInterface;

/** Explains an error with the Anthropic API (the admin's key). */
class AnthropicExplainer
{
    public function __construct(private ?ClientInterface $http = null) {}

    private function client(?string $key = null): Client
    {
        return new Client(apiKey: $key ?? (string) PanelSetting::get('ai.anthropic_key'), requestOptions: [
            'transporter' => $this->http ?? new GuzzleClient(['timeout' => 120, 'connect_timeout' => 10]),
            'maxRetries' => 2,
        ]);
    }

    /**
     * @param  array<string, mixed>  $context
     * @return array{result: array<string, mixed>, usage: array<string, mixed>}
     */
    public function explain(string $source, string $text, array $context, ?string $key = null): array
    {
        $model = Ai::model();
        try {
            $message = $this->client($key)->beta->messages->create(
                maxTokens: 16000,
                model: $model,
                system: Ai::SYSTEM_PROMPT,
                messages: [['role' => 'user', 'content' => Ai::userMessage($source, $text, $context)]],
                outputConfig: ['effort' => 'medium', 'format' => ['type' => 'json_schema', 'schema' => Ai::SCHEMA]],
                // if the model declines for policy reasons, the API retries on its default fallback model
                fallbacks: 'default',
                betas: ['server-side-fallback-2026-07-01'],
            );
        } catch (AuthenticationException|PermissionDeniedException $e) {
            throw new AiException(__('The Anthropic API refused the key (admin → AI assistance).'));
        } catch (RateLimitException|InternalServerException $e) {
            throw new AiException(__('The Anthropic API is busy; trying again shortly.'), retry: true);
        } catch (BadRequestException $e) {
            throw new AiException(__('The Anthropic API refused the request: :e', ['e' => $e->getMessage()]));
        } catch (APIStatusException $e) {
            throw new AiException(__('The Anthropic API answered with an error: :e', ['e' => $e->getMessage()]));
        } catch (APIConnectionException $e) {
            throw new AiException(__('The Anthropic API could not be reached.'), retry: true);
        }

        if ($message->stopReason === 'refusal') {
            throw new AiException(__('The model declined to explain this text.'));
        }
        if ($message->stopReason === 'max_tokens') {
            throw new AiException(__('The answer was cut off; try again with fewer lines.'));
        }
        $json = null;
        foreach ($message->content as $block) {
            if ($block->type === 'text') {
                $json = json_decode($block->text, true);
                break;
            }
        }
        if (! is_array($json) || ! isset($json['summary'], $json['fix_steps'])) {
            throw new AiException(__('The model\'s answer could not be read.'), retry: true);
        }

        return ['result' => self::clean($json), 'usage' => [
            'model' => $message->model, 'input_tokens' => $message->usage->inputTokens, 'output_tokens' => $message->usage->outputTokens,
        ]];
    }

    /** Only the expected fields, as plain strings. */
    public static function clean(array $r): array
    {
        $s = fn ($v, $max = 2000) => mb_substr(is_string($v) ? trim($v) : '', 0, $max);

        return [
            'summary' => $s($r['summary'] ?? ''),
            'likely_cause' => $s($r['likely_cause'] ?? ''),
            'fix_steps' => array_values(array_filter(array_map(fn ($x) => $s($x, 1000), array_slice(is_array($r['fix_steps'] ?? null) ? $r['fix_steps'] : [], 0, 8)))),
            'who_can_fix' => in_array($r['who_can_fix'] ?? '', ['site_owner', 'server_admin', 'either'], true) ? $r['who_can_fix'] : 'unknown',
            'confidence' => in_array($r['confidence'] ?? '', ['low', 'medium', 'high'], true) ? $r['confidence'] : 'low',
            'notes' => $s($r['notes'] ?? ''),
        ];
    }
}
