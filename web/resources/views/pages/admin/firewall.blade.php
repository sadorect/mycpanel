<?php

use App\Audit\AuditLogger;
use App\Services\Agent\AgentClient;
use App\Services\Agent\AgentException;
use Flux\Flux;
use Illuminate\Support\Facades\Auth;
use Livewire\Attributes\Locked;
use Livewire\Attributes\Title;
use Livewire\Component;

/**
 * The server's firewall (nftables) and fail2ban. Turning the firewall on or
 * changing its rules is applied live and confirmed by the next request this
 * page makes: if the change cut the administrator off, that request never
 * arrives and the agent puts the previous rules back after two minutes.
 */
new #[Title('Firewall')] class extends Component {
    public bool $available = true;
    public ?string $loadError = null;
    public ?array $status = null;

    public bool $enabled = false;
    /** @var list<array{port: string, proto: string, from: string, note: string}> */
    public array $rules = [];
    public string $blocked = '';

    public ?array $preview = null;
    public ?string $error = null;
    #[Locked]
    public ?string $token = null;

    public bool $f2bEnabled = false;
    public int $maxRetry = 5;
    public int $findMin = 10;
    public int $banMin = 60;
    public string $ignoreIps = '';
    public bool $escalating = true;
    public ?array $f2bPreview = null;

    public function mount(): void
    {
        $this->authorizeAdmin();
        $this->load(true);
        // reaching this page proves the panel is reachable: confirm a change left pending
        if ($this->status['pending'] ?? false) {
            $this->token = $this->status['token'] ?? null;
            $this->confirm();
        }
    }

    private function load(bool $fill): void
    {
        try {
            $this->status = app(AgentClient::class)->firewall();
        } catch (AgentException $e) {
            $this->available = $e->getCode() !== 503;
            $this->loadError = $this->available ? __('The host agent is not reachable.') : null;
            $this->status = null;

            return;
        }
        if (! $fill) {
            return;
        }
        $s = $this->status['settings'] ?? [];
        $this->enabled = (bool) ($s['enabled'] ?? false);
        $this->rules = array_map(fn ($r) => ['port' => (string) $r['port'], 'proto' => $r['proto'], 'from' => implode(', ', $r['from'] ?? []), 'note' => $r['note'] ?? ''], $s['rules'] ?? []);
        $this->blocked = implode("\n", $s['blocked'] ?? []);
        $f = $this->status['fail2ban']['settings'] ?? [];
        $this->f2bEnabled = (bool) ($f['enabled'] ?? false);
        $this->maxRetry = (int) ($f['max_retry'] ?? 5);
        $this->findMin = (int) ($f['find_min'] ?? 10);
        $this->banMin = (int) ($f['ban_min'] ?? 60);
        $this->ignoreIps = implode("\n", $f['ignore_ips'] ?? []);
        $this->escalating = (bool) ($f['escalating'] ?? true);
    }

    public function addRule(): void
    {
        $this->rules[] = ['port' => '', 'proto' => 'tcp', 'from' => '', 'note' => ''];
    }

    public function removeRule(int $i): void
    {
        unset($this->rules[$i]);
        $this->rules = array_values($this->rules);
    }

    private function settings(): array
    {
        $list = fn (string $s) => array_values(array_filter(array_map('trim', preg_split('/[\s,]+/', $s) ?: [])));

        return [
            'enabled' => $this->enabled,
            'rules' => array_map(fn ($r) => ['port' => trim((string) $r['port']), 'proto' => $r['proto'], 'from' => $list((string) $r['from']), 'note' => trim((string) $r['note'])], $this->rules),
            'blocked' => $list($this->blocked),
        ];
    }

    public function previewFirewall(): void
    {
        $this->authorizeAdmin();
        $this->validate([
            'rules' => ['array', 'max:200'],
            'rules.*.port' => ['required', 'regex:/^\d{1,5}(-\d{1,5})?$/'],
            'rules.*.proto' => ['required', 'in:tcp,udp'],
            'rules.*.from' => ['nullable', 'string', 'max:2000'],
            'rules.*.note' => ['nullable', 'string', 'max:60'],
            'blocked' => ['nullable', 'string', 'max:60000'],
        ], ['rules.*.port.regex' => __('A port (8080) or range (6000-6010).')]);
        $this->error = null;
        $me = request()->ip();
        try {
            $this->preview = app(AgentClient::class)->applyFirewall($this->settings(), true);
        } catch (AgentException $e) {
            $this->preview = null;
            $this->error = $e->isPermanent() || in_array($e->getCode(), [409, 422], true) ? $e->detail() : __('The host agent is not reachable.');

            return;
        }
        if ($me && in_array($me, $this->settings()['blocked'], true)) {
            $this->preview['warning'] = __('You are connecting from :ip, which this would block.', ['ip' => $me]);
        }
        Flux::modal('firewall-change')->show();
    }

    public function applyFirewall(): void
    {
        $this->authorizeAdmin();
        abort_unless($this->preview, 422);
        try {
            $res = app(AgentClient::class)->applyFirewall($this->settings());
        } catch (AgentException $e) {
            report($e);
            $this->error = $e->isPermanent() || in_array($e->getCode(), [409, 422], true) ? $e->detail() : __('The host agent is not reachable.');

            return;
        }
        AuditLogger::record($this->enabled ? 'firewall.changed' : 'firewall.disabled', null, ['rules' => count($this->rules), 'blocked' => count($this->settings()['blocked'])]);
        $this->preview = null;
        Flux::modal('firewall-change')->close();
        if (($res['status'] ?? '') === 'pending') {
            $this->token = $res['token'];
            // a second request from the browser: it only arrives if the panel is still reachable
            $this->js('$wire.confirm()');
        } else {
            Flux::toast(variant: 'success', text: __('Firewall turned off.'));
            $this->load(true);
        }
    }

    public function confirm(): void
    {
        $this->authorizeAdmin();
        if (! $this->token) {
            return;
        }
        try {
            app(AgentClient::class)->confirmFirewall($this->token);
            AuditLogger::record('firewall.confirmed');
            Flux::toast(variant: 'success', text: __('Firewall rules applied and kept.'));
        } catch (AgentException $e) {
            report($e);
            $this->error = $e->detail();
        }
        $this->token = null;
        $this->load(true);
    }

    private function f2bSettings(): array
    {
        return ['enabled' => $this->f2bEnabled, 'max_retry' => $this->maxRetry, 'find_min' => $this->findMin, 'ban_min' => $this->banMin,
            'ignore_ips' => array_values(array_filter(array_map('trim', preg_split('/[\s,]+/', $this->ignoreIps) ?: []))), 'escalating' => $this->escalating];
    }

    public function previewFail2ban(): void
    {
        $this->authorizeAdmin();
        $this->validate([
            'maxRetry' => ['required', 'integer', 'between:1,100'],
            'findMin' => ['required', 'integer', 'between:1,10080'],
            'banMin' => ['required', 'integer', 'min:-1', 'max:525600', 'not_in:0'],
            'ignoreIps' => ['nullable', 'string', 'max:5000'],
        ]);
        $this->error = null;
        try {
            $this->f2bPreview = app(AgentClient::class)->setFail2ban($this->f2bSettings(), true);
        } catch (AgentException $e) {
            $this->f2bPreview = null;
            $this->addError('maxRetry', $e->isPermanent() || $e->getCode() === 422 ? $e->detail() : __('The host agent is not reachable.'));

            return;
        }
        Flux::modal('fail2ban-change')->show();
    }

    public function applyFail2ban(): void
    {
        $this->authorizeAdmin();
        abort_unless($this->f2bPreview, 422);
        try {
            app(AgentClient::class)->setFail2ban($this->f2bSettings());
        } catch (AgentException $e) {
            report($e);
            $this->addError('maxRetry', $e->detail());
            Flux::modal('fail2ban-change')->close();

            return;
        }
        AuditLogger::record('fail2ban.changed', null, $this->f2bSettings());
        $this->f2bPreview = null;
        Flux::modal('fail2ban-change')->close();
        Flux::toast(variant: 'success', text: __('Saved.'));
        $this->load(false);
    }

    public function unban(string $address): void
    {
        $this->authorizeAdmin();
        try {
            app(AgentClient::class)->unban($address);
        } catch (AgentException $e) {
            Flux::toast(variant: 'danger', text: $e->detail());

            return;
        }
        AuditLogger::record('fail2ban.unbanned', null, ['address' => $address]);
        Flux::toast(variant: 'success', text: __(':ip unbanned.', ['ip' => $address]));
        $this->load(false);
    }

    private function authorizeAdmin(): void
    {
        abort_unless(Auth::user()?->isAdmin(), 403);
    }
};
?>

<div class="flex h-full w-full max-w-5xl flex-1 flex-col gap-6">
    <x-page-header icon="shield-exclamation" :title="__('Firewall')" />

    @if (! $available)
        <flux:callout variant="warning" icon="exclamation-triangle">{{ __('Firewall management is not enabled on the agent (start it with --firewall; it needs nftables).') }}</flux:callout>
    @elseif ($loadError)
        <flux:callout variant="danger" icon="exclamation-triangle">{{ $loadError }}</flux:callout>
    @elseif ($status)
        @if ($error)
            <flux:callout variant="danger" icon="exclamation-triangle" data-test="error">{{ $error }}</flux:callout>
        @endif
        @if ($token)
            <flux:callout variant="warning" icon="clock" data-test="pending">{{ __('Applied; confirming… If this page stops responding, the previous rules come back by themselves within two minutes.') }}</flux:callout>
        @endif

        <flux:card class="space-y-4">
            <div class="flex items-center justify-between">
                <flux:heading size="lg">{{ __('Incoming traffic') }}</flux:heading>
                <flux:badge :color="($status['live'] ?? false) ? 'green' : 'zinc'" data-test="fw-state">{{ ($status['live'] ?? false) ? __('Filtering') : __('Not filtering') }}</flux:badge>
            </div>
            @if (! empty($status['conflict']))
                <flux:callout variant="warning" icon="exclamation-triangle" data-test="conflict">{{ $status['conflict'] }}</flux:callout>
            @endif
            <flux:text>{{ __('When on, only the ports below are reachable from the internet; everything else is dropped. Replies to connections this server makes, and the server\'s own traffic, always get through. The SSH ports are always open, so you cannot lock yourself out of the server.') }}</flux:text>
            <flux:switch wire:model.live="enabled" :label="__('Filter incoming traffic')" />

            <div>
                <flux:heading>{{ __('Open for what this server runs') }}</flux:heading>
                <ul class="mt-1 text-sm" data-test="managed">
                    @foreach ($status['managed'] ?? [] as $o)
                        <li><span class="font-mono">{{ $o['port'] }}/{{ $o['proto'] }}</span> — {{ $o['why'] }}</li>
                    @endforeach
                </ul>
                <flux:text size="sm" class="mt-1">{{ __('These follow the features: setting up mail or webmail opens their ports.') }}</flux:text>
            </div>

            <div class="space-y-2">
                <flux:heading>{{ __('Your own openings') }}</flux:heading>
                @foreach ($rules as $i => $r)
                    <div class="grid grid-cols-12 items-end gap-2" wire:key="rule-{{ $i }}">
                        <flux:input wire:model="rules.{{ $i }}.port" class="col-span-2 font-mono" :label="$i === 0 ? __('Port') : null" placeholder="8080" />
                        <flux:select wire:model="rules.{{ $i }}.proto" class="col-span-2" :label="$i === 0 ? __('Protocol') : null">
                            <flux:select.option value="tcp">TCP</flux:select.option>
                            <flux:select.option value="udp">UDP</flux:select.option>
                        </flux:select>
                        <flux:input wire:model="rules.{{ $i }}.from" class="col-span-4 font-mono" :label="$i === 0 ? __('Only from (empty: anyone)') : null" placeholder="198.51.100.7, 10.0.0.0/8" />
                        <flux:input wire:model="rules.{{ $i }}.note" class="col-span-3" :label="$i === 0 ? __('Note') : null" />
                        <flux:button class="col-span-1" icon="x-mark" variant="ghost" wire:click="removeRule({{ $i }})" />
                        <div class="col-span-12"><flux:error name="rules.{{ $i }}.port" /></div>
                    </div>
                @endforeach
                <flux:button size="sm" icon="plus" wire:click="addRule">{{ __('Add an opening') }}</flux:button>
            </div>

            <flux:textarea wire:model="blocked" rows="3" class="font-mono" :label="__('Blocked addresses')" :description="__('One address or range per line (203.0.113.9, 198.51.100.0/24). They cannot reach anything on this server, SSH included. You are connecting from :ip.', ['ip' => request()->ip()])" />
            <div><flux:button variant="primary" wire:click="previewFirewall">{{ __('Review and apply') }}</flux:button></div>
        </flux:card>

        <flux:card class="space-y-4">
            <flux:heading size="lg">{{ __('Password-guessing protection (fail2ban)') }}</flux:heading>
            @if (! ($status['fail2ban']['installed'] ?? false))
                <flux:callout variant="warning" icon="exclamation-triangle" data-test="f2b-missing">{{ __('fail2ban is not installed: apt install fail2ban python3-systemd, then come back here.') }}</flux:callout>
            @else
                <flux:text>{{ __('Addresses that fail to log in too often are banned for a while: SSH and SFTP, mail apps and webmail (when mail is set up) and this panel.') }}</flux:text>
                <flux:switch wire:model.live="f2bEnabled" :label="__('Ban addresses that keep failing to log in')" />
                <div class="grid gap-3 md:grid-cols-3">
                    <flux:input wire:model="maxRetry" type="number" min="1" max="100" :label="__('Failures allowed')" />
                    <flux:input wire:model="findMin" type="number" min="1" :label="__('Within (minutes)')" />
                    <flux:input wire:model="banMin" type="number" min="-1" :label="__('Ban for (minutes, -1 = for ever)')" />
                </div>
                <flux:error name="maxRetry" />
                <flux:checkbox wire:model="escalating" :label="__('Ban repeat offenders longer each time (up to a week)')" />
                <flux:textarea wire:model="ignoreIps" rows="2" class="font-mono" :label="__('Never ban')" :description="__('Your office or monitoring addresses, one per line.')" />
                <div><flux:button variant="primary" wire:click="previewFail2ban">{{ __('Review and save') }}</flux:button></div>

                @if (($status['fail2ban']['settings']['enabled'] ?? false))
                    <div class="space-y-2" data-test="jails">
                        <flux:heading>{{ __('Jails') }} @if (! ($status['fail2ban']['running'] ?? false)) <flux:badge size="sm" color="red">{{ __('fail2ban is not running') }}</flux:badge> @endif</flux:heading>
                        @foreach ($status['fail2ban']['jails'] ?? [] as $j)
                            <div class="text-sm" wire:key="jail-{{ $j['name'] }}">
                                <span class="font-medium">{{ $j['why'] }}</span> <span class="font-mono text-zinc-500">({{ $j['name'] }})</span> —
                                @if ($j['running'])
                                    {{ trans_choice(':n failing now|:n failing now', $j['failed'], ['n' => $j['failed']]) }}, {{ trans_choice(':n banned|:n banned', count($j['banned']), ['n' => count($j['banned'])]) }}
                                @else
                                    <span class="text-amber-600">{{ __('not running') }}</span>
                                @endif
                                @foreach ($j['banned'] as $ip)
                                    <span class="ms-2 inline-flex items-center gap-1 font-mono">{{ $ip }} <flux:button size="xs" variant="ghost" wire:click="unban('{{ $ip }}')">{{ __('Unban') }}</flux:button></span>
                                @endforeach
                            </div>
                        @endforeach
                    </div>
                @endif
            @endif
        </flux:card>
    @endif

    <flux:modal name="firewall-change" class="md:w-[44rem]">
        <div class="space-y-4">
            <flux:heading size="lg">{{ $enabled ? __('Apply firewall rules') : __('Turn the firewall off') }}</flux:heading>
            @if ($preview)
                @if (! empty($preview['warning']))
                    <flux:callout variant="danger" icon="exclamation-triangle">{{ $preview['warning'] }}</flux:callout>
                @endif
                <ul class="list-disc ps-5 text-sm">
                    @foreach ($preview['steps'] ?? [] as $s)
                        <li>{{ $s }}</li>
                    @endforeach
                </ul>
                @if (! empty($preview['ruleset']))
                    <details class="text-xs"><summary class="cursor-pointer">{{ __('The rules (nftables)') }}</summary><pre class="mt-2 max-h-72 overflow-auto rounded bg-zinc-100 p-2 dark:bg-zinc-800">{{ $preview['ruleset'] }}</pre></details>
                @endif
            @endif
            <div class="flex justify-end gap-2">
                <flux:modal.close><flux:button variant="ghost">{{ __('Cancel') }}</flux:button></flux:modal.close>
                <flux:button variant="primary" wire:click="applyFirewall">{{ __('Apply') }}</flux:button>
            </div>
        </div>
    </flux:modal>

    <flux:modal name="fail2ban-change" class="md:w-[36rem]">
        <div class="space-y-4">
            <flux:heading size="lg">{{ __('Save fail2ban settings') }}</flux:heading>
            <ul class="list-disc ps-5 text-sm">
                @foreach ($f2bPreview['steps'] ?? [] as $s)
                    <li>{{ $s }}</li>
                @endforeach
            </ul>
            <div class="flex justify-end gap-2">
                <flux:modal.close><flux:button variant="ghost">{{ __('Cancel') }}</flux:button></flux:modal.close>
                <flux:button variant="primary" wire:click="applyFail2ban">{{ __('Save') }}</flux:button>
            </div>
        </div>
    </flux:modal>
</div>
