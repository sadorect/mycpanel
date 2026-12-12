{{-- The answer of "Explain this error" (App\Livewire\Concerns\ExplainsErrors). --}}
@php($ex = $this->explanation())
<flux:modal name="explain-error" class="w-full max-w-2xl" @close="$wire.set('explanationId', null)">
    <div class="space-y-4" @if ($ex?->isActive()) wire:poll.2s @endif data-test="explanation">
        <div>
            <flux:heading size="lg">{{ __('Explain this error') }}</flux:heading>
            @if ($ex)<flux:text size="sm">{{ $ex->title }}</flux:text>@endif
        </div>

        @if ($explainRefusal)
            <flux:callout variant="warning" icon="exclamation-triangle">{{ $explainRefusal }}</flux:callout>
        @elseif ($ex?->isActive())
            <flux:text><flux:icon.arrow-path class="inline size-4 animate-spin" /> {{ __('Reading the error…') }}</flux:text>
        @elseif ($ex?->status === 'failed')
            <flux:callout variant="danger" icon="exclamation-triangle">{{ $ex->error }}</flux:callout>
        @elseif ($ex?->status === 'done')
            @php($r = $ex->result)
            <div class="space-y-3 text-sm">
                <p class="text-base font-medium">{{ $r['summary'] }}</p>
                <div>
                    <flux:heading size="sm">{{ __('Likely cause') }}</flux:heading>
                    <p>{{ $r['likely_cause'] }}</p>
                </div>
                @if (! empty($r['fix_steps']))
                    <div>
                        <flux:heading size="sm">{{ __('How to fix it') }}</flux:heading>
                        <ol class="ms-5 list-decimal space-y-1">
                            @foreach ($r['fix_steps'] as $step)<li>{{ $step }}</li>@endforeach
                        </ol>
                    </div>
                @endif
                @if ($r['notes'])<p class="text-zinc-600 dark:text-zinc-400">{{ $r['notes'] }}</p>@endif
                <div class="flex flex-wrap gap-2">
                    <flux:badge size="sm" :color="['high' => 'green', 'medium' => 'amber'][$r['confidence']] ?? 'zinc'">{{ ['high' => __('Fairly sure'), 'medium' => __('Probably'), 'low' => __('A guess')][$r['confidence']] ?? $r['confidence'] }}</flux:badge>
                    @if ($r['who_can_fix'] === 'server_admin')<flux:badge size="sm" color="blue">{{ __('Needs the server administrator') }}</flux:badge>@endif
                    @if ($ex->cached)<flux:badge size="sm" color="zinc">{{ __('Answer to the same text, given earlier') }}</flux:badge>@endif
                </div>
            </div>
            <flux:text size="sm" class="text-zinc-500">{{ __('Written by an AI from the text below: it can be wrong. Check before you change anything; nothing was changed for you.') }}</flux:text>
        @endif

        @if ($ex)
            <details class="text-sm">
                <summary class="cursor-pointer text-zinc-600 dark:text-zinc-400">{{ __('What was sent') }}@if ($ex->redacted) ({{ trans_choice(':n secret value removed|:n secret values removed', $ex->redacted, ['n' => $ex->redacted]) }})@endif</summary>
                <pre class="mt-2 max-h-64 overflow-auto rounded bg-zinc-100 p-2 text-xs whitespace-pre-wrap dark:bg-zinc-800" data-test="sent">{{ json_encode($ex->context, JSON_PRETTY_PRINT | JSON_UNESCAPED_SLASHES | JSON_UNESCAPED_UNICODE) }}

{{ $ex->input }}</pre>
            </details>
        @endif
        @php($u = $this->explanationUsage())
        <flux:text size="sm" class="text-zinc-500">{{ __(':used of :cap explanations used this month.', $u) }}</flux:text>
    </div>
</flux:modal>
