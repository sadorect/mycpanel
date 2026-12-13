<?php

use App\Audit\AuditLogger;
use App\Models\Domain;
use App\Services\Agent\AgentClient;
use App\Services\Agent\AgentException;
use Flux\Flux;
use Illuminate\Support\Facades\Auth;
use Livewire\Attributes\Title;
use Livewire\Component;

new #[Title('SFTP access')] class extends Component {
    public ?string $account = null;
    public bool $enable = true;
    public ?array $preview = null;
    public ?string $error = null;

    public function confirm(string $user, bool $enable): void
    {
        $this->authorizeAdmin();
        abort_unless(Domain::where('system_user', $user)->exists(), 404);
        $this->account = $user;
        $this->enable = $enable;
        $this->reset('preview', 'error');
        try {
            $this->preview = app(AgentClient::class)->setSftpAccess($user, $enable, dryRun: true);
        } catch (AgentException $e) {
            report($e);
            $this->error = $e->isPermanent() ? $e->detail() : __('The host agent is not reachable.');
        }
        Flux::modal('sftp-change')->show();
    }

    public function apply(): void
    {
        $this->authorizeAdmin();
        abort_unless($this->account && $this->preview, 422);
        $this->error = null;
        try {
            $res = app(AgentClient::class)->setSftpAccess($this->account, $this->enable);
        } catch (AgentException $e) {
            report($e);
            $this->error = $e->isPermanent() || $e->getCode() === 422 ? $e->detail() : __('The host agent is not reachable.');

            return;
        }
        $owner = Domain::where('system_user', $this->account)->first()?->owner;
        AuditLogger::record($this->enable ? 'sftp.enabled' : 'sftp.disabled', $owner, ['user' => $this->account, 'status' => $res['status'] ?? null]);
        Flux::modal('sftp-change')->close();
        Flux::toast(variant: 'success', text: $this->enable ? __('SFTP enabled for :u', ['u' => $this->account]) : __('SFTP disabled for :u', ['u' => $this->account]));
        $this->reset('account', 'preview');
    }

    public function with(): array
    {
        $this->authorizeAdmin();
        $data = null;
        $agentError = null;
        try {
            $data = app(AgentClient::class)->sftpAccounts();
        } catch (AgentException $e) {
            report($e);
            $agentError = $e->getCode() === 503 ? __('SFTP management is not enabled on the agent (start it with --sftp).') : __('The host agent is not reachable.');
        }
        $sites = Domain::with('owner')->orderBy('domain')->get()->groupBy('system_user');

        return ['accounts' => $data['accounts'] ?? [], 'passwordsAllowed' => $data['passwords_allowed'] ?? false, 'agentError' => $agentError, 'sites' => $sites];
    }

    private function authorizeAdmin(): void
    {
        abort_unless(Auth::user()?->isAdmin(), 403);
    }
};
?>

<div class="flex h-full w-full flex-1 flex-col gap-4">
    <x-page-header icon="folder-arrow-down" :title="__('SFTP access')" />
    <flux:text>
        {{ __('Site owners upload files over SFTP, jailed to their home directory (no shell). Owners add their SSH keys or set a password on "My sites".') }}
        @unless ($passwordsAllowed)
            {{ __('Password logins are disabled on this server: keys only.') }}
        @endunless
    </flux:text>

    @if ($agentError)
        <flux:callout variant="warning" icon="exclamation-triangle">{{ $agentError }}</flux:callout>
    @endif

    <flux:table>
        <flux:table.columns>
            <flux:table.column>{{ __('Account') }}</flux:table.column>
            <flux:table.column>{{ __('Owner and sites') }}</flux:table.column>
            <flux:table.column>{{ __('Login methods') }}</flux:table.column>
            <flux:table.column>{{ __('SFTP') }}</flux:table.column>
            <flux:table.column></flux:table.column>
        </flux:table.columns>
        <flux:table.rows>
            @foreach ($accounts as $a)
                @php($own = $sites->get($a['user']))
                <flux:table.row :key="$a['user']" data-test="sftp-account">
                    <flux:table.cell class="font-mono">{{ $a['user'] }}</flux:table.cell>
                    <flux:table.cell>
                        {{ $own?->first()?->owner?->name ?? '—' }}
                        <div class="text-xs text-zinc-500">{{ $own?->pluck('domain')->join(', ') }}</div>
                    </flux:table.cell>
                    <flux:table.cell>
                        {{ trans_choice(':n key|:n keys', count($a['keys']), ['n' => count($a['keys'])]) }}{{ $a['password_set'] ? ', '.__('password') : '' }}
                    </flux:table.cell>
                    <flux:table.cell>
                        <flux:badge size="sm" :color="$a['enabled'] ? 'green' : 'zinc'">{{ $a['enabled'] ? __('enabled') : __('off') }}</flux:badge>
                    </flux:table.cell>
                    <flux:table.cell>
                        <flux:button size="sm" wire:click="confirm('{{ $a['user'] }}', {{ $a['enabled'] ? 'false' : 'true' }})">
                            {{ $a['enabled'] ? __('Disable') : __('Enable') }}
                        </flux:button>
                    </flux:table.cell>
                </flux:table.row>
            @endforeach
        </flux:table.rows>
    </flux:table>

    <flux:modal name="sftp-change" class="max-w-2xl">
        <div class="space-y-4">
            <flux:heading size="lg">{{ $enable ? __('Enable SFTP for :u', ['u' => $account]) : __('Disable SFTP for :u', ['u' => $account]) }}</flux:heading>
            @if ($enable)
                <flux:text>{{ __("The home directory becomes root-owned (an SSH requirement for the jail): the owner can no longer create files directly in it, only in the folders inside it, which stay theirs.") }}</flux:text>
            @else
                <flux:text>{{ __('Open sessions are ended. Keys and the password are kept, so access can be turned back on.') }}</flux:text>
            @endif
            @if ($error)
                <flux:callout variant="danger" icon="exclamation-triangle"><pre class="whitespace-pre-wrap text-xs">{{ $error }}</pre></flux:callout>
            @endif
            @if ($preview)
                <ol class="list-decimal space-y-1 ps-6 text-sm" data-test="sftp-preview">
                    @forelse ($preview['steps'] ?? [] as $step)
                        <li>{{ $step }}</li>
                    @empty
                        <li>{{ __('Nothing to change.') }}</li>
                    @endforelse
                </ol>
                @foreach ($preview['notes'] ?? [] as $note)
                    <flux:text class="text-amber-600">{{ $note }}</flux:text>
                @endforeach
            @endif
            <div class="flex justify-end gap-2">
                <flux:modal.close><flux:button variant="ghost">{{ __('Cancel') }}</flux:button></flux:modal.close>
                @if ($preview)
                    <flux:button wire:click="apply" :variant="$enable ? 'primary' : 'danger'">{{ $enable ? __('Enable') : __('Disable') }}</flux:button>
                @endif
            </div>
        </div>
    </flux:modal>
</div>
