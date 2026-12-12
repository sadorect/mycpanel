<?php

use App\Audit\AuditLogger;
use Flux\Flux;
use Illuminate\Support\Facades\Auth;
use Livewire\Attributes\Title;
use Livewire\Component;

/** Personal access tokens for the REST API (/api/v1). */
new #[Title('API tokens')] class extends Component {
    public const EXPIRY = ['30' => '30 days', '90' => '90 days', '365' => '1 year', '' => 'Never'];

    public string $name = '';
    public string $access = 'read';
    public string $expires = '90';
    public ?string $plain = null;

    public function create(): void
    {
        $this->validate([
            'name' => ['required', 'string', 'max:60'],
            'access' => ['required', 'in:read,write'],
            'expires' => ['nullable', 'in:30,90,365'],
        ]);
        $user = Auth::user();
        abort_if($user->tokens()->count() >= 20, 422, __('At most 20 tokens.'));
        $abilities = $this->access === 'write' ? ['read', 'write'] : ['read'];
        $token = $user->createToken(trim($this->name), $abilities, $this->expires === '' ? null : now()->addDays((int) $this->expires));
        AuditLogger::record('api.token_created', $user, ['name' => trim($this->name), 'abilities' => $abilities, 'expires_at' => $token->accessToken->expires_at?->toIso8601String()]);
        $this->plain = $token->plainTextToken;
        $this->reset('name');
        Flux::modal('api-token')->show();
    }

    public function forget(): void
    {
        $this->plain = null;
        Flux::modal('api-token')->close();
    }

    public function revoke(int $id): void
    {
        $token = Auth::user()->tokens()->findOrFail($id);
        AuditLogger::record('api.token_revoked', Auth::user(), ['name' => $token->name]);
        $token->delete();
        Flux::toast(variant: 'success', text: __('Token revoked.'));
    }

    public function with(): array
    {
        return ['tokens' => Auth::user()->tokens()->latest('id')->get()];
    }
}; ?>

<section class="w-full">
    @include('partials.settings-heading')

    <flux:heading level="2" class="sr-only">{{ __('API tokens') }}</flux:heading>

    <x-pages::settings.layout :heading="__('API tokens')" :subheading="__('Let scripts use your sites through the REST API at :url', ['url' => url('/api/v1')])">
        <form wire:submit="create" class="space-y-4">
            <flux:input wire:model="name" :label="__('Name')" :placeholder="__('e.g. deploy script')" required maxlength="60" />
            <flux:radio.group wire:model="access" :label="__('Access')">
                <flux:radio value="read" :label="__('Read only')" :description="__('Sites, statistics, logs, databases, mailboxes.')" />
                <flux:radio value="write" :label="__('Read and change')" :description="__('Also create and delete mailboxes and install WordPress.')" />
            </flux:radio.group>
            <flux:select wire:model="expires" :label="__('Expires after')">
                @foreach (self::EXPIRY as $v => $label)
                    <flux:select.option value="{{ $v }}">{{ __($label) }}</flux:select.option>
                @endforeach
            </flux:select>
            <flux:text size="sm">{{ __('A token acts as you on your own sites only, never as an administrator.') }} <flux:link :href="route('docs', 'api')" wire:navigate>{{ __('Using a token with an AI assistant (MCP)') }}</flux:link></flux:text>
            <flux:button type="submit" variant="primary">{{ __('Create token') }}</flux:button>
        </form>

        <div class="mt-8 space-y-2">
            <flux:heading>{{ __('Your tokens') }}</flux:heading>
            @forelse ($tokens as $t)
                <div class="flex items-center justify-between gap-3 rounded-lg border border-zinc-200 px-3 py-2 dark:border-zinc-700">
                    <div class="min-w-0">
                        <div class="font-medium">{{ $t->name }}
                            <flux:badge size="sm" :color="in_array('write', $t->abilities, true) ? 'amber' : 'zinc'">{{ in_array('write', $t->abilities, true) ? __('read and change') : __('read only') }}</flux:badge>
                            @if ($t->expires_at?->isPast())<flux:badge size="sm" color="red">{{ __('expired') }}</flux:badge>@endif
                        </div>
                        <flux:text size="sm">
                            {{ __('Created :c', ['c' => $t->created_at->diffForHumans()]) }} ·
                            {{ $t->last_used_at ? __('last used :u', ['u' => $t->last_used_at->diffForHumans()]) : __('never used') }} ·
                            {{ $t->expires_at ? __('expires :e', ['e' => $t->expires_at->toDateString()]) : __('does not expire') }}
                        </flux:text>
                    </div>
                    <flux:button size="sm" variant="danger" wire:click="revoke({{ $t->id }})" wire:confirm="{{ __('Revoke this token? Scripts using it stop working.') }}">{{ __('Revoke') }}</flux:button>
                </div>
            @empty
                <flux:text size="sm">{{ __('No tokens.') }}</flux:text>
            @endforelse
        </div>

        <flux:modal name="api-token" class="max-w-lg" :dismissible="false" :closable="false">
            @if ($plain)
                <div class="space-y-4" data-test="api-token">
                    <flux:heading size="lg">{{ __('Your new token') }}</flux:heading>
                    <flux:callout variant="warning" icon="key">{{ __('Copy it now: it is shown only once. Send it as "Authorization: Bearer TOKEN".') }}</flux:callout>
                    <flux:input :value="$plain" readonly copyable class="font-mono" />
                    <div class="flex justify-end"><flux:button variant="primary" wire:click="forget">{{ __('I have saved it') }}</flux:button></div>
                </div>
            @endif
        </flux:modal>
    </x-pages::settings.layout>
</section>
