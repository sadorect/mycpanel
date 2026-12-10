@props(['revealed'])
{{-- Shown once after creating a database or resetting its password. --}}
<flux:modal name="db-password" class="max-w-lg" :dismissible="false" :closable="false">
    @if ($revealed)
        <div class="space-y-4" data-test="db-password">
            <flux:heading size="lg">{{ __('Password for :name', ['name' => $revealed['name']]) }}</flux:heading>
            <flux:callout variant="warning" icon="key">
                {{ __('Copy it now. It is not stored anywhere and cannot be shown again; you can only reset it.') }}
            </flux:callout>
            <flux:input :value="$revealed['password']" readonly copyable class="font-mono" :label="__('Password')" />
            <flux:text size="sm">{{ __('Database and username: :name. Host: localhost.', ['name' => $revealed['name']]) }}</flux:text>
            <div class="flex justify-end">
                <flux:button variant="primary" wire:click="forgetPassword">{{ __('I have saved it') }}</flux:button>
            </div>
        </div>
    @endif
</flux:modal>
