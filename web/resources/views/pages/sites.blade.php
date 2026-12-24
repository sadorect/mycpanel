<?php

use App\Enums\DatabaseStatus;
use App\Livewire\Concerns\RevealsDatabasePasswords;
use App\Models\Domain;
use App\Models\HostedDatabase;
use App\Services\Agent\AgentClient;
use App\Services\Agent\AgentException;
use App\Audit\AuditLogger;
use Flux\Flux;
use Illuminate\Support\Facades\Auth;
use Illuminate\Support\Facades\Cache;
use Livewire\Attributes\Title;
use Livewire\Component;

new #[Title('My sites')] class extends Component {
    use RevealsDatabasePasswords;

    /** Owners reset their own database passwords (after confirming their account password). */
    public function resetPassword(int $id): mixed
    {
        $db = HostedDatabase::where('owner_id', Auth::id())->findOrFail($id);
        abort_unless($db->status === DatabaseStatus::Active, 422);

        return $this->resetPasswordFor($db, route('sites'));
    }

    public array $newKey = [];

    /** @var array{user: string, password: string}|null shown once */
    public ?array $sftpRevealed = null;

    public ?string $sftpError = null;

    /** System accounts of this owner's sites. */
    private function ownAccount(string $user): string
    {
        abort_unless(Domain::where('owner_id', Auth::id())->where('system_user', $user)->exists(), 403);

        return $user;
    }

    public function addKey(string $user): void
    {
        $user = $this->ownAccount($user);
        $line = trim($this->newKey[$user] ?? '');
        $this->validate(["newKey.$user" => 'required|string|max:16384'], [], ["newKey.$user" => __('public key')]);
        try {
            $res = app(AgentClient::class)->updateSftpKeys($user, add: [$line]);
        } catch (AgentException $e) {
            report($e);
            $this->addError("newKey.$user", $e->isPermanent() ? $e->detail() : __('The host agent is not reachable.'));

            return;
        }
        Cache::forget('agent.sftp_accounts');
        $added = collect($res['keys'] ?? [])->last();
        AuditLogger::record('sftp.key_added', Auth::user(), ['user' => $user, 'fingerprint' => $added['fingerprint'] ?? null]);
        $this->newKey[$user] = '';
        Flux::toast(variant: 'success', text: __('Key added.'));
    }

    public function removeKey(string $user, string $fingerprint): void
    {
        $user = $this->ownAccount($user);
        try {
            app(AgentClient::class)->updateSftpKeys($user, remove: [$fingerprint]);
        } catch (AgentException $e) {
            report($e);
            Flux::toast(variant: 'danger', text: $e->isPermanent() ? $e->detail() : __('The host agent is not reachable.'));

            return;
        }
        Cache::forget('agent.sftp_accounts');
        AuditLogger::record('sftp.key_removed', Auth::user(), ['user' => $user, 'fingerprint' => $fingerprint]);
        Flux::toast(variant: 'success', text: __('Key removed.'));
    }

    /** A new SFTP password, shown once; needs a recently confirmed account password. */
    public function resetSftpPassword(string $user): mixed
    {
        $user = $this->ownAccount($user);
        if (! $this->passwordRecentlyConfirmed()) {
            session()->put('url.intended', route('sites'));

            return $this->redirectRoute('password.confirm');
        }
        try {
            $res = app(AgentClient::class)->resetSftpPassword($user);
        } catch (AgentException $e) {
            report($e);
            Flux::toast(variant: 'danger', text: __('Password not changed: :e', ['e' => $e->isPermanent() ? $e->detail() : __('The host agent is not reachable.')]));

            return null;
        }
        Cache::forget('agent.sftp_accounts');
        AuditLogger::record('sftp.password_reset', Auth::user(), ['user' => $user]);
        $this->sftpRevealed = ['user' => $user, 'password' => $res['password']];
        Flux::modal('sftp-password')->show();

        return null;
    }

    public function forgetSftpPassword(): void
    {
        $this->sftpRevealed = null;
        Flux::modal('sftp-password')->close();
    }

    public function with(): array
    {
        $databases = HostedDatabase::where('owner_id', Auth::id())->orderBy('name')->get();
        $sizes = $databases->isEmpty() ? [] : Cache::remember('agent.db_list', 60, function () {
            try {
                return collect(app(AgentClient::class)->databases())->mapWithKeys(fn ($d) => [$d['engine'].':'.$d['name'] => $d['size_bytes'] ?? null])->all();
            } catch (AgentException $e) {
                report($e);

                return [];
            }
        });

        $sites = Domain::where('owner_id', Auth::id())->orderBy('domain')->get();
        $sftp = [];
        $sftpPasswords = false;
        if ($sites->isNotEmpty()) {
            try {
                // the usage below refreshes every 30 s on every open page: the agent is asked once for all of them
                $data = Cache::remember('agent.sftp_accounts', 25, fn () => app(AgentClient::class)->sftpAccounts());
                $mine = $sites->pluck('system_user')->unique()->all();
                $sftp = collect($data['accounts'] ?? [])->filter(fn ($a) => in_array($a['user'], $mine, true) && $a['enabled'])->values()->all();
                $sftpPasswords = $data['passwords_allowed'] ?? false;
            } catch (AgentException $e) {
                if ($e->getCode() !== 503) {
                    report($e);
                }
            }
        }

        $usage = [];
        if ($sites->isNotEmpty()) {
            try {
                $mine = $sites->pluck('system_user')->unique()->all();
                $usage = collect(Cache::remember('agent.limits', 25, fn () => app(AgentClient::class)->limits())['accounts'] ?? [])->filter(fn ($a) => in_array($a['user'], $mine, true))->values()->all();
            } catch (AgentException $e) {
                if ($e->getCode() !== 503) {
                    report($e);
                }
            }
        }

        return [
            'sites' => $sites,
            'usage' => $usage,
            'sftp' => $sftp,
            'sftpPasswords' => $sftpPasswords,
            'databases' => $databases,
            'sizes' => $sizes,
        ];
    }
};
?>

<div class="flex h-full w-full flex-1 flex-col gap-4">
    <x-page-header icon="globe-alt" :title="__('My sites')" />
    @forelse ($sites as $site)
        <div class="rounded-xl border border-neutral-200 p-4 dark:border-neutral-700" data-test="site">
            <div class="flex items-center justify-between">
                <div class="font-medium">{{ $site->domain }}</div>
                <flux:badge size="sm" :color="$site->status->color()">{{ $site->status->value }}</flux:badge>
            </div>
            @if ($site->aliases)
                <flux:text size="sm" class="mt-1" data-test="site-aliases">{{ __('Also served as: :names', ['names' => implode(', ', $site->aliases)]) }}</flux:text>
            @endif
            <flux:text size="sm" class="mt-1">{{ __('Files: :path', ['path' => $site->docRoot()]) }}</flux:text>
            <div class="mt-1">@include('partials.cert-badge', ['site' => $site])</div>
            <flux:text size="sm">{{ $site->php_version ? __('PHP :v (runs as :user)', ['v' => $site->php_version, 'user' => $site->system_user]) : __('Static site (no PHP)') }}</flux:text>
        </div>
    @empty
        <flux:text>{{ __('You have no sites yet. An administrator can create one for you.') }}</flux:text>
    @endforelse

    @if ($usage)
        <div wire:poll.30s.visible class="flex flex-col gap-4">
            <flux:heading size="lg" class="mt-4">{{ __('Resource usage') }}</flux:heading>
            @foreach ($usage as $acct)
                <div class="rounded-xl border border-neutral-200 p-4 dark:border-neutral-700" data-test="usage">
                    @if (count($usage) > 1)
                        <div class="mb-2 font-mono text-sm">{{ $acct['user'] }}</div>
                    @endif
                    @include('partials.resource-usage', ['account' => $acct])
                </div>
            @endforeach
        </div>
    @endif

    @if ($databases->isNotEmpty())
        <flux:heading size="lg" class="mt-4">{{ __('Databases') }}</flux:heading>
        @foreach ($databases as $db)
            @php($size = $sizes[$db->engine.':'.$db->name] ?? null)
            @php($c = $db->connection())
            <div class="rounded-xl border border-neutral-200 p-4 dark:border-neutral-700" data-test="database">
                <div class="flex items-center justify-between">
                    <div class="font-medium">{{ $db->name }} <span class="text-sm text-zinc-500">{{ $db->engineLabel() }}</span></div>
                    <div class="flex items-center gap-2">
                        @if ($size !== null)
                            <flux:text size="sm">{{ \Illuminate\Support\Number::fileSize($size) }}</flux:text>
                        @endif
                        <flux:badge size="sm" :color="$db->status->color()">{{ $db->status->value }}</flux:badge>
                    </div>
                </div>
                <flux:text size="sm" class="mt-1 font-mono">
                    {{ __('host :host · port :port · database :db · user :user', ['host' => $c['host'], 'port' => $c['port'], 'db' => $c['database'], 'user' => $c['username']]) }}
                </flux:text>
                @if ($db->status === \App\Enums\DatabaseStatus::Active)
                    <flux:button size="sm" class="mt-2" wire:click="resetPassword({{ $db->id }})">{{ __('Reset password') }}</flux:button>
                    <div class="mt-2 flex flex-wrap gap-2">
                        <flux:button size="sm" icon="table-cells" :href="route('databases.console', $db)" wire:navigate>{{ __('Open') }}</flux:button>
                        <flux:button size="sm" :href="route('databases.access', $db)" wire:navigate>{{ __('Logins & remote access') }}</flux:button>
                    </div>
                @endif
            </div>
        @endforeach
    @endif

    @if ($sftp)
        <flux:heading size="lg" class="mt-4">{{ __('SFTP (file upload)') }}</flux:heading>
        @foreach ($sftp as $acct)
            <div class="space-y-3 rounded-xl border border-neutral-200 p-4 dark:border-neutral-700" data-test="sftp">
                <flux:text size="sm" class="font-mono">
                    {{ __('sftp -P :port :user@:host', ['port' => config('mycpanel.sftp.port'), 'user' => $acct['user'], 'host' => config('mycpanel.sftp.host')]) }}
                </flux:text>
                <flux:text size="sm">
                    {{ __('You see your home directory as /; site files are in /domains/<domain>/. Upload into those folders (the top level itself is read-only).') }}
                </flux:text>
                <div>
                    <flux:text size="sm" class="font-medium">{{ __('SSH keys') }}</flux:text>
                    @forelse ($acct['keys'] as $key)
                        <div class="flex items-center justify-between gap-2 text-sm">
                            <span class="font-mono text-xs">{{ $key['type'] }} {{ $key['fingerprint'] }} <span class="text-zinc-500">{{ $key['comment'] ?? '' }}</span></span>
                            <flux:button size="xs" variant="ghost" wire:click="removeKey('{{ $acct['user'] }}', '{{ $key['fingerprint'] }}')" wire:confirm="{{ __('Remove this key?') }}">{{ __('Remove') }}</flux:button>
                        </div>
                    @empty
                        <flux:text size="sm">{{ __('No keys yet.') }}</flux:text>
                    @endforelse
                    <form wire:submit="addKey('{{ $acct['user'] }}')" class="mt-2 flex items-end gap-2">
                        <flux:input wire:model="newKey.{{ $acct['user'] }}" class="font-mono" :placeholder="__('ssh-ed25519 AAAA... you@laptop')" :label="__('Add a public key (the .pub file)')" />
                        <flux:button type="submit">{{ __('Add') }}</flux:button>
                    </form>
                </div>
                @if ($sftpPasswords)
                    <div class="flex items-center gap-2">
                        <flux:text size="sm">{{ $acct['password_set'] ? __('A password is set.') : __('No password set.') }}</flux:text>
                        <flux:button size="sm" wire:click="resetSftpPassword('{{ $acct['user'] }}')">{{ $acct['password_set'] ? __('Reset password') : __('Set password') }}</flux:button>
                    </div>
                @endif
            </div>
        @endforeach
    @endif

    <flux:modal name="sftp-password" class="max-w-lg" :dismissible="false" :closable="false">
        @if ($sftpRevealed)
            <div class="space-y-4" data-test="sftp-password">
                <flux:heading size="lg">{{ __('SFTP password for :u', ['u' => $sftpRevealed['user']]) }}</flux:heading>
                <flux:callout variant="warning" icon="key">{{ __('Copy it now. It is not stored anywhere and cannot be shown again; you can only reset it.') }}</flux:callout>
                <flux:input :value="$sftpRevealed['password']" readonly copyable class="font-mono" :label="__('Password')" />
                <div class="flex justify-end"><flux:button variant="primary" wire:click="forgetSftpPassword">{{ __('I have saved it') }}</flux:button></div>
            </div>
        @endif
    </flux:modal>

    <x-db-password-modal :revealed="$revealed" />
</div>
