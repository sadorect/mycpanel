<?php

use App\Audit\AuditLogger;
use App\Models\ErrorExplanation;
use App\Models\PanelSetting;
use App\Services\Ai\Ai;
use App\Services\Ai\AiException;
use App\Services\Ai\AnthropicExplainer;
use App\Services\Ai\ClaudeWebExplainer;
use Flux\Flux;
use Illuminate\Support\Facades\Auth;
use Livewire\Attributes\Title;
use Livewire\Component;

/**
 * "Explain this error" (step 32): off until an admin picks a provider.
 * Keys are stored encrypted and never shown again.
 */
new #[Title('AI assistance')] class extends Component {
    public string $provider = '';
    public string $anthropicKey = '';
    public string $model = Ai::DEFAULT_MODEL;
    public string $claudeWebUrl = '';
    public string $claudeWebKey = '';
    public int $cap = Ai::DEFAULT_CAP;
    public ?string $checkResult = null;
    public bool $checkOk = false;

    public function mount(): void
    {
        abort_unless(Auth::user()->isAdmin(), 403);
        $this->provider = (string) PanelSetting::get('ai.provider', '');
        $this->model = Ai::model();
        $this->claudeWebUrl = (string) PanelSetting::get('ai.claude_web_url', '');
        $this->cap = Ai::cap();
    }

    public function save(): void
    {
        abort_unless(Auth::user()->isAdmin(), 403);
        $this->checkResult = null;
        $v = $this->validate([
            'provider' => ['in:,anthropic,claude_web'],
            'model' => ['required', 'in:'.implode(',', array_keys(Ai::MODELS))],
            'cap' => ['required', 'integer', 'min:1', 'max:10000'],
            'anthropicKey' => ['nullable', 'string', 'max:300', 'regex:/^sk-ant-[A-Za-z0-9_-]+$/'],
            'claudeWebUrl' => ['nullable', 'required_if:provider,claude_web', 'url:https', 'max:255'],
            'claudeWebKey' => ['nullable', 'string', 'max:300', 'regex:/^\S+$/'],
        ], ['anthropicKey.regex' => __('An Anthropic API key starts with sk-ant-.'), 'claudeWebUrl.url' => __('Use the https:// address of the claude-web server.')]);
        if ($this->provider === 'anthropic' && $this->anthropicKey === '' && ! PanelSetting::get('ai.anthropic_key')) {
            $this->addError('anthropicKey', __('Enter the API key.'));

            return;
        }
        if ($this->provider === 'claude_web' && $this->claudeWebKey === '' && ! PanelSetting::get('ai.claude_web_key')) {
            $this->addError('claudeWebKey', __('Enter the app key (cwk_…).'));

            return;
        }
        PanelSetting::put('ai.provider', $this->provider ?: null);
        PanelSetting::put('ai.model', $this->model);
        PanelSetting::put('ai.monthly_cap', (string) $this->cap);
        PanelSetting::put('ai.claude_web_url', $this->claudeWebUrl ? rtrim($this->claudeWebUrl, '/') : null);
        if ($this->anthropicKey !== '') {
            PanelSetting::put('ai.anthropic_key', $this->anthropicKey);
        }
        if ($this->claudeWebKey !== '') {
            PanelSetting::put('ai.claude_web_key', $this->claudeWebKey);
        }
        $this->anthropicKey = $this->claudeWebKey = '';
        AuditLogger::record('ai.settings_saved', null, ['provider' => $this->provider ?: 'off', 'model' => $this->model, 'cap' => $this->cap]);
        Flux::toast(variant: 'success', text: $this->provider ? __('Saved. "Explain this error" is on.') : __('Saved. "Explain this error" is off.'));
    }

    public function forgetKeys(): void
    {
        abort_unless(Auth::user()->isAdmin(), 403);
        foreach (['ai.provider', 'ai.anthropic_key', 'ai.claude_web_key'] as $k) {
            PanelSetting::put($k, null);
        }
        $this->provider = '';
        AuditLogger::record('ai.keys_removed', null, []);
        Flux::toast(text: __('Keys removed; "Explain this error" is off.'));
    }

    /** Tries the saved settings: a short sample error (Anthropic), or the key and profile (claude-web, free). */
    public function check(): void
    {
        abort_unless(Auth::user()->isAdmin(), 403);
        $this->checkOk = false;
        try {
            match (Ai::provider()) {
                'anthropic' => app(AnthropicExplainer::class)->explain('log', 'PHP Fatal error:  Allowed memory size of 134217728 bytes exhausted (tried to allocate 20480 bytes) in /home/demo/public_html/wp-includes/class-wpdb.php on line 2187',
                    ['domain' => 'example.com', 'php_version' => '8.4', 'log_file' => 'PHP error log']),
                'claude_web' => app(ClaudeWebExplainer::class)->check((string) PanelSetting::get('ai.claude_web_url'), (string) PanelSetting::get('ai.claude_web_key')),
                default => throw new AiException(__('Save a provider and its key first.')),
            };
            $this->checkOk = true;
            $this->checkResult = __('It works.');
        } catch (AiException $e) {
            $this->checkResult = $e->getMessage();
        }
    }

    public function with(): array
    {
        return [
            'active' => Ai::provider(),
            'hasAnthropicKey' => (bool) PanelSetting::get('ai.anthropic_key'),
            'hasClaudeWebKey' => (bool) PanelSetting::get('ai.claude_web_key'),
            'month' => ErrorExplanation::where('created_at', '>=', now()->startOfMonth())->where('cached', false)->where('status', 'done')->count(),
            'recent' => ErrorExplanation::with('user')->latest('id')->limit(15)->get(),
        ];
    }
}; ?>

<div class="flex flex-col gap-6">
    <div class="flex items-center gap-2">
        <flux:heading size="xl">{{ __('AI assistance') }}</flux:heading>
        <flux:badge size="sm" :color="$active ? 'green' : 'zinc'">{{ $active ? __('on') : __('off') }}</flux:badge>
    </div>
    <flux:text>{{ __('"Explain this error" adds a button to site error logs, failed deploys and alerts. It sends the error lines and a few facts about the site (domain, PHP version, WordPress or Git deploys) to the AI provider below, and shows a likely cause and fix. Passwords, keys, tokens and .env values are removed from the text first, and the user can see exactly what was sent. It only reads: it never changes anything.') }}</flux:text>

    <flux:card>
        <form wire:submit="save" class="space-y-4">
            <flux:radio.group wire:model.live="provider" :label="__('Provider')">
                <flux:radio value="" :label="__('Off')" />
                <flux:radio value="anthropic" :label="__('Anthropic API')" :description="__('With an API key from the Claude Console; billed per use to that account.')" />
                <flux:radio value="claude_web" :label="__('claude-web Jobs API')" :description="__('A claude-web server with the profile error_explain, and an app key allowed to use it.')" />
            </flux:radio.group>

            @if ($provider === 'anthropic')
                <flux:input type="password" wire:model="anthropicKey" :label="__('API key')" :placeholder="$hasAnthropicKey ? __('saved: leave empty to keep it') : 'sk-ant-…'" autocomplete="new-password" />
                <flux:select wire:model="model" :label="__('Model')">
                    @foreach (Ai::MODELS as $id => $name)
                        <flux:select.option :value="$id">{{ $name }}</flux:select.option>
                    @endforeach
                </flux:select>
            @elseif ($provider === 'claude_web')
                <flux:input wire:model="claudeWebUrl" :label="__('Address')" placeholder="https://claude-web.example.com" />
                <flux:input type="password" wire:model="claudeWebKey" :label="__('App key')" :placeholder="$hasClaudeWebKey ? __('saved: leave empty to keep it') : 'cwk_…'" autocomplete="new-password" />
            @endif

            <flux:input type="number" wire:model="cap" min="1" max="10000" class="max-w-48" :label="__('Explanations per user per month')" :description="__('Answers reused for the same text do not count.')" />

            <div class="flex flex-wrap gap-2">
                <flux:button type="submit" variant="primary">{{ __('Save') }}</flux:button>
                @if ($active)
                    <flux:button wire:click="check" wire:loading.attr="disabled">{{ $active === 'anthropic' ? __('Try it with a sample error') : __('Check the key') }}</flux:button>
                @endif
                @if ($hasAnthropicKey || $hasClaudeWebKey)
                    <flux:button variant="ghost" wire:click="forgetKeys" wire:confirm="{{ __('Remove the saved keys and turn this off?') }}">{{ __('Remove keys') }}</flux:button>
                @endif
            </div>
            @if ($checkResult)
                <flux:callout :variant="$checkOk ? 'success' : 'danger'" :icon="$checkOk ? 'check-circle' : 'exclamation-triangle'" data-test="check-result">{{ $checkResult }}</flux:callout>
            @endif
        </form>
    </flux:card>

    <flux:card class="space-y-2">
        <flux:heading size="lg">{{ __('Use') }}</flux:heading>
        <flux:text>{{ trans_choice(':n explanation this month.|:n explanations this month.', $month, ['n' => $month]) }}</flux:text>
        <ul class="text-sm">
            @foreach ($recent as $e)
                <li class="py-1" wire:key="ex-{{ $e->id }}">
                    <span class="text-zinc-500">{{ $e->created_at->diffForHumans() }}</span> · {{ $e->user?->username }} · {{ $e->title }} ·
                    <flux:badge size="sm" :color="['done' => 'green', 'failed' => 'red'][$e->status] ?? 'blue'">{{ $e->cached ? __('reused') : $e->status }}</flux:badge>
                    @if (isset($e->usage['input_tokens'])) <span class="text-zinc-500">{{ __(':i in / :o out tokens', ['i' => number_format($e->usage['input_tokens']), 'o' => number_format($e->usage['output_tokens'] ?? 0)]) }}</span>@endif
                    @if (isset($e->usage['cost_usd_estimate'])) <span class="text-zinc-500">~${{ number_format((float) $e->usage['cost_usd_estimate'], 3) }}</span>@endif
                </li>
            @endforeach
        </ul>
    </flux:card>
</div>
