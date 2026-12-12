<?php

namespace App\Services\Ai;

use App\Models\ErrorExplanation;
use App\Models\PanelSetting;
use App\Models\User;

/**
 * "Explain this error" (step 32): settings and limits. Off until an admin
 * chooses a provider: the Anthropic API with a key, or a claude-web
 * server's Jobs API (profile error_explain) with an app key.
 */
class Ai
{
    public const MODELS = ['claude-opus-5-5' => 'Claude Opus 5.5', 'claude-sonnet-5-5' => 'Claude Sonnet 5.5', 'claude-haiku-5-5' => 'Claude Haiku 5.5'];

    public const DEFAULT_MODEL = 'claude-opus-5-5';

    public const DEFAULT_CAP = 30;

    /** anthropic, claude_web, or null when off (or not set up completely) */
    public static function provider(): ?string
    {
        return match (PanelSetting::get('ai.provider')) {
            'anthropic' => PanelSetting::get('ai.anthropic_key') ? 'anthropic' : null,
            'claude_web' => PanelSetting::get('ai.claude_web_url') && PanelSetting::get('ai.claude_web_key') ? 'claude_web' : null,
            default => null,
        };
    }

    public static function enabled(): bool
    {
        return self::provider() !== null;
    }

    public static function model(): string
    {
        $m = (string) PanelSetting::get('ai.model', self::DEFAULT_MODEL);

        return array_key_exists($m, self::MODELS) ? $m : self::DEFAULT_MODEL;
    }

    /** Explanations a user may ask for each calendar month. */
    public static function cap(): int
    {
        return (int) PanelSetting::get('ai.monthly_cap', self::DEFAULT_CAP);
    }

    /** This month's explanations that reached the provider (answers reused from earlier ones are free). */
    public static function used(User $u): int
    {
        return ErrorExplanation::where('user_id', $u->id)->where('cached', false)->where('status', '!=', 'failed')
            ->where('created_at', '>=', now()->startOfMonth())->count();
    }

    /** The JSON the provider answers with. */
    public const SCHEMA = [
        'type' => 'object',
        'properties' => [
            'summary' => ['type' => 'string', 'description' => 'What went wrong, in one or two plain sentences.'],
            'likely_cause' => ['type' => 'string', 'description' => 'The most likely cause, and how sure that is.'],
            'fix_steps' => ['type' => 'array', 'items' => ['type' => 'string'], 'description' => 'Up to six concrete steps, in order.'],
            'who_can_fix' => ['type' => 'string', 'enum' => ['site_owner', 'server_admin', 'either', 'unknown']],
            'confidence' => ['type' => 'string', 'enum' => ['low', 'medium', 'high']],
            'notes' => ['type' => 'string', 'description' => 'Caveats or what to check first; may be empty.'],
        ],
        'required' => ['summary', 'likely_cause', 'fix_steps', 'who_can_fix', 'confidence', 'notes'],
        'additionalProperties' => false,
    ];

    public const SYSTEM_PROMPT = <<<'TXT'
You explain errors to the people who run websites on a shared Linux hosting server managed by the mycpanel control panel. The reader is usually a site owner who is not a system administrator; sometimes it is the server's administrator.

You get the error text (log lines, a failed deploy's output or a panel alert) and some facts about the site. Secrets were removed before you saw the text and show as [removed]; never ask for them.

Explain what the error means, its most likely cause and how to fix it:
- Be concrete: name the file, setting, command or panel page involved when the text shows it. The panel has pages for PHP version and settings, files, databases, cron, logs, Git deploys, backups, mail and DNS.
- Site owners cannot use root or change server-wide settings; when a fix needs the administrator, say so with who_can_fix.
- If several lines show different problems, explain the one that most likely breaks the site and mention the others briefly in notes.
- If the text is not enough to tell, say what to look at next and use low confidence. Do not invent details that are not in the text.
- Plain language, short sentences, no markdown.
TXT;

    /** @param array<string, mixed> $context */
    public static function userMessage(string $source, string $text, array $context): string
    {
        $what = match ($source) {
            'deploy' => 'the output of a failed Git deploy',
            'alert' => 'an alert raised by the panel',
            default => 'lines from the site\'s '.($context['log_file'] ?? 'error').' log',
        };

        return "Facts about the site (JSON):\n".json_encode($context, JSON_UNESCAPED_SLASHES | JSON_UNESCAPED_UNICODE)
            ."\n\nBelow is $what. Explain it.\n\n<error_text>\n$text\n</error_text>";
    }
}
