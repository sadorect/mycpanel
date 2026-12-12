<?php

namespace App\Services\Ai;

use App\Audit\AuditLogger;
use App\Jobs\ExplainError;
use App\Models\ErrorExplanation;
use App\Models\User;

/** Starts an explanation: gathers and redacts the text, enforces the cap, reuses earlier answers. */
class Explainer
{
    public function __construct(private ErrorSources $sources, private Redactor $redactor) {}

    public function start(User $user, string $source, string $ref, string $file = '', string $grep = ''): ErrorExplanation
    {
        if (! Ai::enabled()) {
            throw new AiException(__('Explaining errors is turned off on this server.'));
        }
        $g = $this->sources->gather($user, $source, $ref, $file, $grep);
        [$text, $removed] = $this->redactor->redact($g['text']);
        $hash = hash('sha256', json_encode([$source, $text, $g['context']]));

        $e = new ErrorExplanation(['user_id' => $user->id, 'domain_id' => $g['domain']?->id, 'source' => $source, 'title' => mb_substr($g['title'], 0, 250),
            'input' => $text, 'context' => $g['context'], 'redacted' => $removed, 'hash' => $hash]);

        // the same text was explained lately: show that answer, at no cost
        $earlier = ErrorExplanation::where('hash', $hash)->where('status', 'done')->where('created_at', '>=', now()->subDays(30))->latest('id')->first();
        if ($earlier) {
            $e->forceFill(['status' => 'done', 'cached' => true, 'provider' => $earlier->provider, 'result' => $earlier->result, 'finished_at' => now()])->save();

            return $e;
        }
        if (Ai::used($user) >= Ai::cap()) {
            throw new AiException(__('You have used this month\'s :n explanations.', ['n' => Ai::cap()]));
        }
        $e->provider = Ai::provider();
        $e->save();
        AuditLogger::record('ai.explain_requested', $g['domain']?->owner, ['source' => $source, 'title' => $e->title, 'provider' => $e->provider, 'removed' => $removed]);
        ExplainError::dispatch($e->id);

        return $e;
    }
}
