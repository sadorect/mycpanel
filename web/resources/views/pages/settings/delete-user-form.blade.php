<?php

use App\Hosting\AccountDeletion;
use Illuminate\Support\Facades\Auth;
use Livewire\Component;

new class extends Component {
    public function with(): array
    {
        return ['blockers' => AccountDeletion::blockers(Auth::user())];
    }
}; ?>

<section class="mt-10 space-y-6">
    <div class="relative mb-5">
        <flux:heading>{{ __('Delete account') }}</flux:heading>
        <flux:subheading>{{ __('Delete your panel account, its sign-in methods and API tokens') }}</flux:subheading>
    </div>

    @if ($blockers)
        <flux:callout icon="information-circle" data-test="delete-user-blocked">
            <flux:callout.heading>{{ __('Your account still owns resources on the server') }}</flux:callout.heading>
            <flux:callout.text>
                {{ __('You have :what. An administrator must remove them before your account can be deleted, so nothing is left running without an owner.', ['what' => implode(', ', $blockers)]) }}
            </flux:callout.text>
        </flux:callout>
    @else
        <flux:modal.trigger name="confirm-user-deletion">
            <flux:button variant="danger" data-test="delete-user-button">
                {{ __('Delete account') }}
            </flux:button>
        </flux:modal.trigger>

        <livewire:pages::settings.delete-user-modal />
    @endif
</section>
