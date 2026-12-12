<?php

namespace App\Livewire\Concerns;

use App\Models\ErrorExplanation;
use App\Services\Ai\Ai;
use App\Services\Ai\AiException;
use App\Services\Ai\Explainer;
use Flux\Flux;
use Illuminate\Support\Facades\Auth;

/**
 * "Explain this error" on a page: explainError() starts one, the modal in
 * partials/explain-modal shows it. Everything is checked again on the
 * server (the arguments come from the browser).
 */
trait ExplainsErrors
{
    public ?int $explanationId = null;

    public ?string $explainRefusal = null;

    public function aiEnabled(): bool
    {
        return Ai::enabled();
    }

    public function explainError(string $source, string $ref, string $file = '', string $grep = ''): void
    {
        $this->explanationId = null;
        $this->explainRefusal = null;
        try {
            $this->explanationId = app(Explainer::class)->start(Auth::user(), $source, $ref, $file, $grep)->id;
        } catch (AiException $e) {
            $this->explainRefusal = $e->getMessage();
        }
        Flux::modal('explain-error')->show();
    }

    public function explanation(): ?ErrorExplanation
    {
        return $this->explanationId ? ErrorExplanation::where('user_id', Auth::id())->find($this->explanationId) : null;
    }

    public function explanationUsage(): array
    {
        return ['used' => Ai::used(Auth::user()), 'cap' => Ai::cap()];
    }
}
