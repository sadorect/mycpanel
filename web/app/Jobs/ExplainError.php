<?php

namespace App\Jobs;

use App\Models\ErrorExplanation;
use App\Services\Ai\AiException;
use App\Services\Ai\AnthropicExplainer;
use App\Services\Ai\ClaudeWebExplainer;
use Illuminate\Contracts\Queue\ShouldQueue;
use Illuminate\Foundation\Queue\Queueable;
use Throwable;

/**
 * Asks the provider about one error. Anthropic answers in one call;
 * claude-web runs a job, which this asks about every few seconds.
 */
class ExplainError implements ShouldQueue
{
    use Queueable;

    public int $tries = 120;

    public int $maxExceptions = 3;

    public int $timeout = 300;

    public function __construct(public int $explanationId)
    {
        $this->onConnection(config('mycpanel.long_jobs.connection'))->onQueue('long');
    }

    public function handle(AnthropicExplainer $anthropic, ClaudeWebExplainer $claudeWeb): void
    {
        $e = ErrorExplanation::find($this->explanationId);
        if (! $e || ! $e->isActive()) {
            return;
        }
        if ($e->created_at->lt(now()->subMinutes(15))) {
            $this->finish($e, error: __('No answer came within 15 minutes.'));

            return;
        }
        $e->forceFill(['status' => 'running'])->save();
        try {
            if ($e->provider === 'claude_web') {
                if (! $e->remote_id) {
                    $e->forceFill(['remote_id' => $claudeWeb->submit('mycpanel-explain-'.$e->id, $e->source, $e->input, $e->context)])->save();
                    $this->release(5);

                    return;
                }
                $r = $claudeWeb->poll($e->remote_id);
                if ($r['status'] === 'running') {
                    $this->release(5);

                    return;
                }
                $r['status'] === 'done' ? $this->finish($e, $r['result'], $r['usage']) : $this->finish($e, error: $r['error']);

                return;
            }
            $r = $anthropic->explain($e->source, $e->input, $e->context);
            $this->finish($e, $r['result'], $r['usage']);
        } catch (AiException $x) {
            if ($x->retry && $this->attempts() < 6) {
                $this->release(20 * $this->attempts());

                return;
            }
            $this->finish($e, error: $x->getMessage());
        }
    }

    public function failed(Throwable $x): void
    {
        if ($e = ErrorExplanation::find($this->explanationId)) {
            $this->finish($e, error: __('The explanation failed: :e', ['e' => mb_substr($x->getMessage(), 0, 500)]));
        }
    }

    private function finish(ErrorExplanation $e, ?array $result = null, ?array $usage = null, ?string $error = null): void
    {
        $e->forceFill(['status' => $error === null ? 'done' : 'failed', 'result' => $result, 'usage' => $usage, 'error' => $error, 'finished_at' => now()])->save();
    }
}
