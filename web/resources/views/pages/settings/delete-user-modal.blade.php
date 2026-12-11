<?php

use App\Audit\AuditLogger;
use App\Concerns\PasswordValidationRules;
use App\Hosting\AccountDeletion;
use App\Livewire\Actions\Logout;
use Illuminate\Support\Facades\Auth;
use Livewire\Component;

new class extends Component {
    use PasswordValidationRules;

    public string $password = '';

    /**
     * Delete the currently authenticated user.
     */
    public function deleteUser(Logout $logout): void
    {
        $this->validate([
            'password' => $this->currentPasswordRules(),
        ]);

        $user = Auth::user();
        // nothing may be left on the server without an owner
        if ($blockers = AccountDeletion::blockers($user)) {
            $this->addError('password', __('You still have :what. Ask an administrator to remove them first.', ['what' => implode(', ', $blockers)]));

            return;
        }
        // Log out first: logging out saves the user's remember token, which
        // would write a deleted user back. The deletion is attributed to them.
        $logout();
        AuditLogger::actingAs($user, fn () => AccountDeletion::delete($user));

        $this->redirect('/', navigate: true);
    }
}; ?>

<flux:modal name="confirm-user-deletion" :show="$errors->isNotEmpty()" focusable class="max-w-lg">
    <form method="POST" wire:submit="deleteUser" class="space-y-6">
        <div>
            <flux:heading size="lg">{{ __('Are you sure you want to delete your account?') }}</flux:heading>

            <flux:subheading>
                {{ __('Your account, its passkeys, two-factor settings and API tokens are deleted permanently. Enter your password to confirm.') }}
            </flux:subheading>
        </div>

        <flux:input wire:model="password" :label="__('Password')" type="password" viewable />

        <div class="flex justify-end space-x-2 rtl:space-x-reverse">
            <flux:modal.close>
                <flux:button variant="filled">{{ __('Cancel') }}</flux:button>
            </flux:modal.close>

            <flux:button variant="danger" type="submit" data-test="confirm-delete-user-button">
                {{ __('Delete account') }}
            </flux:button>
        </div>
    </form>
</flux:modal>
