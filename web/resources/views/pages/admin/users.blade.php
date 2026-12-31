<?php

use App\Audit\AuditLogger;
use App\Enums\Role;
use App\Http\Middleware\EnsureSignupsOpen;
use App\Jobs\ApplyPlanLimits;
use App\Models\PanelSetting;
use App\Models\Plan;
use App\Models\User;
use Flux\Flux;
use Illuminate\Support\Facades\Auth;
use Illuminate\Support\Facades\Password;
use Livewire\Attributes\Title;
use Livewire\Attributes\Url;
use Livewire\Component;
use Livewire\WithPagination;

new #[Title('Users')] class extends Component {
    use WithPagination;

    #[Url(except: '')]
    public string $search = '';

    #[Url(except: '')]
    public string $role = '';

    #[Url(except: '')]
    public string $status = '';

    public bool $signupsOpen = true;

    public function mount(): void
    {
        $this->signupsOpen = EnsureSignupsOpen::open();
    }

    public function updatedSignupsOpen(): void
    {
        $this->authorizeAdmin();
        PanelSetting::put(EnsureSignupsOpen::SETTING, $this->signupsOpen ? null : true);
        AuditLogger::record('admin.signups_changed', null, ['open' => $this->signupsOpen]);
        Flux::toast(variant: 'success', text: $this->signupsOpen ? __('Anyone can sign up now.') : __('Sign-ups are closed.'));
    }

    public function updating(string $property): void
    {
        if (in_array($property, ['search', 'role', 'status'], true)) {
            $this->resetPage();
        }
    }

    public function with(): array
    {
        $this->authorizeAdmin();

        $users = User::query()
            ->when($this->search !== '', fn ($q) => $q->where(function ($q) {
                $term = '%'.str_replace(['%', '_'], ['\%', '\_'], $this->search).'%';
                $q->where('name', 'like', $term)->orWhere('username', 'like', $term)->orWhere('email', 'like', $term);
            }))
            ->when(Role::tryFrom($this->role), fn ($q, $role) => $q->where('role', $role->value))
            ->when($this->status === 'active', fn ($q) => $q->where('is_active', true))
            ->when($this->status === 'disabled', fn ($q) => $q->where('is_active', false))
            ->when($this->status === 'unverified', fn ($q) => $q->whereNull('email_verified_at'))
            ->orderBy('id')
            ->paginate(15);

        return ['users' => $users, 'roles' => Role::cases(), 'plans' => Plan::orderBy('name')->pluck('name', 'id')];
    }

    public function toggleActive(int $id): void
    {
        $user = $this->target($id);
        $this->guardLastAdmin($user, losingAccess: $user->is_active);

        $user->forceFill(['is_active' => ! $user->is_active])->save();
        Flux::toast(variant: 'success', text: $user->is_active ? __('Account enabled.') : __('Account disabled.'));
    }

    public function setRole(int $id, string $role): void
    {
        $user = $this->target($id);
        $new = Role::tryFrom($role) ?? abort(422);
        $this->guardLastAdmin($user, losingAccess: $new !== Role::Admin);

        $user->forceFill(['role' => $new])->save();
        Flux::toast(variant: 'success', text: __('Role changed to :role.', ['role' => $new->label()]));
    }

    public function resendVerification(int $id): void
    {
        $this->authorizeAdmin();
        $user = User::findOrFail($id);

        if ($user->hasVerifiedEmail()) {
            Flux::toast(variant: 'warning', text: __('Email is already verified.'));

            return;
        }

        $user->sendEmailVerificationNotification();
        AuditLogger::record('admin.verification_sent', $user);
        Flux::toast(variant: 'success', text: __('Verification email sent.'));
    }

    public function markVerified(int $id): void
    {
        $this->authorizeAdmin();
        $user = User::findOrFail($id);
        $user->markEmailAsVerified();
        Flux::toast(variant: 'success', text: __('Email marked as verified.'));
    }

    public function sendReset(int $id): void
    {
        $this->authorizeAdmin();
        $user = User::findOrFail($id);

        $status = Password::sendResetLink(['email' => $user->email]);
        AuditLogger::record('admin.reset_link_sent', $user, ['status' => $status]);
        Flux::toast(
            variant: $status === Password::RESET_LINK_SENT ? 'success' : 'danger',
            text: $status === Password::RESET_LINK_SENT ? __('Password reset link sent.') : __($status),
        );
    }

    private function authorizeAdmin(): void
    {
        abort_unless(Auth::user()?->isAdmin(), 403);
    }

    /** Load a user for a mutating action: admin only, never yourself. */
    /** $planId '' removes the plan (no limits). Admins may change their own plan too. */
    public function setPlan(int $id, string $planId): void
    {
        $this->authorizeAdmin();
        $user = User::findOrFail($id);
        $plan = $planId === '' ? null : Plan::findOrFail((int) $planId);
        if ($user->plan_id === $plan?->id) {
            return;
        }
        $old = $user->plan?->name;
        $user->forceFill(['plan_id' => $plan?->id])->save();
        AuditLogger::record('plan.assigned', $user, ['from' => $old, 'to' => $plan?->name]);
        if ($plan?->limits) {
            ApplyPlanLimits::dispatch($user->id);
        }
        Flux::toast(variant: 'success', text: $plan ? __(':u is now on :p.', ['u' => $user->name, 'p' => $plan->name]) : __(':u has no plan now.', ['u' => $user->name]));
    }

    private function target(int $id): User
    {
        $this->authorizeAdmin();
        $user = User::findOrFail($id);
        abort_if($user->is(Auth::user()), 422, __('You cannot change your own role or status.'));

        return $user;
    }

    /** Never let the panel end up with no active admin. */
    private function guardLastAdmin(User $user, bool $losingAccess): void
    {
        if (! $losingAccess || ! $user->isAdmin() || ! $user->is_active) {
            return;
        }

        $others = User::where('role', Role::Admin->value)->where('is_active', true)->whereKeyNot($user->id)->count();
        abort_if($others === 0, 422, __('At least one active admin is required.'));
    }
};
?>

<div class="flex h-full w-full flex-1 flex-col gap-4">
    <x-page-header icon="users" :title="__('Users')" />
    <flux:switch wire:model.live="signupsOpen" align="left" :label="__('Allow new sign-ups')"
        :description="__('Shows the sign-up page to visitors. When off, nobody can create an account themselves; existing accounts keep working.')" />
    <div class="flex flex-wrap items-end gap-3">
        <flux:input wire:model.live.debounce.300ms="search" :label="__('Search')" icon="magnifying-glass" :placeholder="__('Name, username or email')" class="max-w-sm" />
        <flux:select wire:model.live="role" :label="__('Role')" class="max-w-40">
            <flux:select.option value="">{{ __('All roles') }}</flux:select.option>
            @foreach ($roles as $r)
                <flux:select.option :value="$r->value">{{ $r->label() }}</flux:select.option>
            @endforeach
        </flux:select>
        <flux:select wire:model.live="status" :label="__('Status')" class="max-w-40">
            <flux:select.option value="">{{ __('All') }}</flux:select.option>
            <flux:select.option value="active">{{ __('Active') }}</flux:select.option>
            <flux:select.option value="disabled">{{ __('Disabled') }}</flux:select.option>
            <flux:select.option value="unverified">{{ __('Email unverified') }}</flux:select.option>
        </flux:select>
    </div>

    <flux:table :paginate="$users">
        <flux:table.columns>
            <flux:table.column>{{ __('User') }}</flux:table.column>
            <flux:table.column>{{ __('Role') }}</flux:table.column>
            <flux:table.column>{{ __('Status') }}</flux:table.column>
            <flux:table.column>{{ __('Plan') }}</flux:table.column>
            <flux:table.column>{{ __('Joined') }}</flux:table.column>
            <flux:table.column></flux:table.column>
        </flux:table.columns>
        <flux:table.rows>
            @forelse ($users as $user)
                <flux:table.row :key="$user->id">
                    <flux:table.cell>
                        <div class="font-medium">{{ $user->name }} <span class="text-zinc-500">@ {{ $user->username }}</span></div>
                        <div class="text-sm text-zinc-500">{{ $user->email }}</div>
                    </flux:table.cell>
                    <flux:table.cell>
                        <flux:badge size="sm" :color="$user->isAdmin() ? 'purple' : 'zinc'">{{ $user->role->label() }}</flux:badge>
                    </flux:table.cell>
                    <flux:table.cell>
                        <div class="flex flex-wrap gap-1">
                            <flux:badge size="sm" :color="$user->is_active ? 'green' : 'red'">{{ $user->is_active ? __('Active') : __('Disabled') }}</flux:badge>
                            @unless ($user->hasVerifiedEmail())
                                <flux:badge size="sm" color="amber">{{ __('Unverified') }}</flux:badge>
                            @endunless
                        </div>
                    </flux:table.cell>
                    <flux:table.cell>
                        <select class="rounded-md border border-zinc-200 bg-white px-2 py-1 text-sm dark:border-zinc-600 dark:bg-zinc-800" aria-label="{{ __('Plan of :u', ['u' => $user->name]) }}"
                            wire:change="setPlan({{ $user->id }}, $event.target.value)" wire:key="plan-{{ $user->id }}-{{ $user->plan_id }}">
                            <option value="" @selected($user->plan_id === null)>{{ __('No plan') }}</option>
                            @foreach ($plans as $pid => $pname)
                                <option value="{{ $pid }}" @selected($user->plan_id === $pid)>{{ $pname }}</option>
                            @endforeach
                        </select>
                    </flux:table.cell>
                    <flux:table.cell>{{ $user->created_at?->diffForHumans() }}</flux:table.cell>
                    <flux:table.cell>
                        @unless ($user->is(auth()->user()))
                            <flux:dropdown align="end">
                                <flux:button size="sm" variant="ghost" icon="ellipsis-horizontal" :aria-label="__('Actions for :name', ['name' => $user->username])" />
                                <flux:menu>
                                    <flux:menu.item wire:click="toggleActive({{ $user->id }})" wire:confirm="{{ $user->is_active ? __('Disable this account?') : __('Enable this account?') }}">
                                        {{ $user->is_active ? __('Disable account') : __('Enable account') }}
                                    </flux:menu.item>
                                    <flux:menu.item wire:click="setRole({{ $user->id }}, '{{ $user->isAdmin() ? 'user' : 'admin' }}')" wire:confirm="{{ __('Change this user\'s role?') }}">
                                        {{ $user->isAdmin() ? __('Make regular user') : __('Make admin') }}
                                    </flux:menu.item>
                                    @unless ($user->hasVerifiedEmail())
                                        <flux:menu.item wire:click="resendVerification({{ $user->id }})">{{ __('Resend verification email') }}</flux:menu.item>
                                        <flux:menu.item wire:click="markVerified({{ $user->id }})">{{ __('Mark email verified') }}</flux:menu.item>
                                    @endunless
                                    <flux:menu.item wire:click="sendReset({{ $user->id }})">{{ __('Send password reset link') }}</flux:menu.item>
                                    <flux:menu.separator />
                                    <flux:menu.item :href="route('admin.audit', ['search' => $user->email])" wire:navigate>{{ __('View activity') }}</flux:menu.item>
                                </flux:menu>
                            </flux:dropdown>
                        @endunless
                    </flux:table.cell>
                </flux:table.row>
            @empty
                <flux:table.row>
                    <flux:table.cell colspan="6" class="text-center text-zinc-500">{{ __('No users match.') }}</flux:table.cell>
                </flux:table.row>
            @endforelse
        </flux:table.rows>
    </flux:table>
</div>
