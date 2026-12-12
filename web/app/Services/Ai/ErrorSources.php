<?php

namespace App\Services\Ai;

use App\Models\Alert;
use App\Models\Deployment;
use App\Models\Domain;
use App\Models\User;
use App\Models\WordPressInstall;
use App\Services\Agent\AgentClient;
use App\Services\Agent\AgentException;

/**
 * Gathers the text of an error the user may see: a site's error log
 * (owner or admin), a failed deploy (owner or admin), an alert (admins).
 */
class ErrorSources
{
    public const LOG_FILES = ['error' => 'web server error log', 'php-error' => 'PHP error log', 'php-slow' => 'slow PHP requests log'];

    public const MAX_CHARS = 12000;

    public function __construct(private AgentClient $agent) {}

    /** @return array{domain: ?Domain, title: string, text: string, context: array<string, mixed>} */
    public function gather(User $user, string $source, string $ref, string $file = '', string $grep = ''): array
    {
        return match ($source) {
            'log' => $this->log($user, $ref, $file, $grep),
            'deploy' => $this->deploy($user, (int) $ref),
            'alert' => $this->alert($user, (int) $ref),
            default => abort(404),
        };
    }

    private function site(User $user, string $domain): Domain
    {
        $d = Domain::where('domain', $domain)->first();
        abort_unless($d && ($user->isAdmin() || $d->owner_id === $user->id), 403);

        return $d;
    }

    private function log(User $user, string $domain, string $file, string $grep): array
    {
        $d = $this->site($user, $domain);
        abort_unless(array_key_exists($file, self::LOG_FILES), 422);
        try {
            $log = $this->agent->siteLog($d->domain, $file, 60, mb_substr(trim($grep), 0, 200));
        } catch (AgentException $e) {
            throw new AiException($e->isPermanent() ? $e->detail() : __('The host agent is not reachable.'));
        }
        $text = implode("\n", $log['lines'] ?? []);
        if (trim($text) === '') {
            throw new AiException(__('There is nothing in this log to explain.'));
        }

        return ['domain' => $d, 'title' => __(':log of :d', ['log' => ucfirst(self::LOG_FILES[$file]), 'd' => $d->domain]),
            'text' => self::tail($text), 'context' => $this->context($d) + ['log_file' => self::LOG_FILES[$file]]];
    }

    private function deploy(User $user, int $id): array
    {
        $run = Deployment::with('domain')->find($id);
        abort_unless($run && $run->domain, 404);
        $d = $this->site($user, $run->domain->domain);
        if (! in_array($run->status, ['failed', 'interrupted'], true)) {
            throw new AiException(__('Only failed deploys can be explained.'));
        }
        $text = "Deploy of branch {$run->branch}".($run->commit ? ' at commit '.substr($run->commit, 0, 12) : '')." failed:\n".($run->error ?? '(no error message)');
        try {
            $log = (string) ($this->agent->deployStatus($d->domain, $run->id)['log'] ?? '');
            if (trim($log) !== '') {
                $text .= "\n\nEnd of the deploy log:\n".implode("\n", array_slice(explode("\n", rtrim($log)), -80));
            }
        } catch (AgentException $e) {
            // the error message alone still says something
        }

        return ['domain' => $d, 'title' => __('Failed deploy of :d', ['d' => $d->domain]), 'text' => self::tail($text),
            'context' => $this->context($d) + ['build_script' => $d->deploy?->build_script ? mb_substr($d->deploy->build_script, 0, 1000) : null]];
    }

    private function alert(User $user, int $id): array
    {
        abort_unless($user->isAdmin(), 403);
        $a = Alert::find($id);
        abort_unless($a, 404);
        $domain = str_contains($a->key, ':') ? Domain::where('domain', substr($a->key, strpos($a->key, ':') + 1))->first() : null;

        return ['domain' => $domain, 'title' => $a->title, 'text' => self::tail($a->title."\n".$a->message),
            'context' => ($domain ? $this->context($domain) : []) + ['alert_kind' => $a->kind, 'severity' => $a->severity, 'reader' => 'server administrator']];
    }

    /** @return array<string, mixed> facts about the site (no secrets) */
    private function context(Domain $d): array
    {
        return array_filter([
            'domain' => $d->domain,
            'php_version' => $d->php_version,
            'web_folder' => $d->web_dir ?: 'public_html',
            'wordpress' => WordPressInstall::where('domain_id', $d->id)->exists() ?: null,
            'git_deploys' => $d->deploy()->exists() ?: null,
        ], fn ($v) => $v !== null && $v !== '');
    }

    private static function tail(string $text): string
    {
        return mb_strlen($text) > self::MAX_CHARS ? '…'.mb_substr($text, -self::MAX_CHARS) : $text;
    }
}
