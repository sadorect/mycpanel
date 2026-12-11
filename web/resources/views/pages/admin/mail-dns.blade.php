<?php

use App\Audit\AuditLogger;
use App\Models\Domain;
use App\Services\Agent\AgentClient;
use App\Services\Agent\AgentException;
use Flux\Flux;
use Illuminate\Support\Facades\Auth;
use Livewire\Attributes\Title;
use Livewire\Component;

/**
 * Server-wide mail and DNS settings: this server's name servers (and their
 * glue addresses), the public IPs new zones point at, secondary servers;
 * the mail host name, the certificate it uses and the message size limit.
 */
new #[Title('Mail & DNS settings')] class extends Component {
    /** @var list<array{host: string, ipv4: string, ipv6: string}> */
    public array $nameservers = [];
    public string $ipv4 = '';
    public string $ipv6 = '';
    public string $secondaries = '';
    public string $hostmaster = '';
    public int $ttl = 3600;

    public string $mailHostname = '';
    public string $certDomain = '';
    public int $sizeLimit = 25;

    public bool $spamEnabled = false;
    public bool $greylisting = true;
    public float $junkScore = 6;
    public float $rejectScore = 15;
    public bool $srs = false;

    /** dns | setup | teardown */
    public ?string $action = null;
    public ?array $preview = null;
    public ?string $error = null;

    public bool $dnsOn = true;
    public bool $mailOn = true;

    public function mount(): void
    {
        $this->authorizeAdmin();
        $agent = app(AgentClient::class);
        try {
            $s = $agent->dnsOverview()['settings'] ?? [];
            $this->nameservers = array_map(fn ($n) => ['host' => $n['host'] ?? '', 'ipv4' => $n['ipv4'] ?? '', 'ipv6' => $n['ipv6'] ?? ''], $s['nameservers'] ?? []);
            $this->ipv4 = $s['ipv4'] ?? '';
            $this->ipv6 = $s['ipv6'] ?? '';
            $this->secondaries = implode("\n", $s['secondaries'] ?? []);
            $this->hostmaster = $s['hostmaster'] ?? '';
            $this->ttl = ($s['ttl'] ?? 0) ?: 3600;
        } catch (AgentException $e) {
            $this->dnsOn = $e->getCode() !== 503;
        }
        try {
            $ov = $agent->mailOverview();
            $m = $ov['setup'] ?? [];
            $this->mailHostname = $m['hostname'] ?? '';
            $this->certDomain = $m['cert_domain'] ?? '';
            $this->sizeLimit = ($m['size_limit_mb'] ?? 0) ?: 25;
            $spam = $m['spam'] ?? [];
            $this->spamEnabled = (bool) ($spam['enabled'] ?? false);
            $this->greylisting = (bool) ($spam['greylisting'] ?? ! $this->spamEnabled);
            $this->junkScore = (float) (($spam['junk_score'] ?? 0) ?: 6);
            $this->rejectScore = (float) (($spam['reject_score'] ?? 0) ?: 15);
            // on by default where postsrsd is installed
            $this->srs = ($m['enabled'] ?? false) ? (bool) ($m['srs'] ?? false) : (bool) ($ov['srs_available'] ?? false);
        } catch (AgentException $e) {
            $this->mailOn = $e->getCode() !== 503;
        }
        while (count($this->nameservers) < 2) {
            $this->nameservers[] = ['host' => '', 'ipv4' => '', 'ipv6' => ''];
        }
    }

    public function addNameserver(): void
    {
        $this->nameservers[] = ['host' => '', 'ipv4' => '', 'ipv6' => ''];
    }

    public function removeNameserver(int $i): void
    {
        unset($this->nameservers[$i]);
        $this->nameservers = array_values($this->nameservers);
    }

    private function dnsSettings(): array
    {
        return [
            'nameservers' => array_values(array_map(fn ($n) => array_filter(['host' => strtolower(trim($n['host'])), 'ipv4' => trim($n['ipv4']), 'ipv6' => trim($n['ipv6'])]),
                array_filter($this->nameservers, fn ($n) => trim($n['host']) !== ''))),
            'ipv4' => trim($this->ipv4), 'ipv6' => trim($this->ipv6),
            'secondaries' => array_values(array_filter(array_map('trim', preg_split('/[\s,]+/', $this->secondaries)))),
            'hostmaster' => trim($this->hostmaster), 'ttl' => $this->ttl,
        ];
    }

    private function run(bool $dryRun): array
    {
        $agent = app(AgentClient::class);

        return match ($this->action) {
            'dns' => $agent->setDnsSettings($this->dnsSettings(), $dryRun),
            'setup' => $agent->mailSetup(strtolower(trim($this->mailHostname)), $this->certDomain, $this->sizeLimit, $dryRun, $this->spamSettings(), $this->srs),
            'teardown' => $agent->mailTeardown($dryRun),
        };
    }

    private function spamSettings(): array
    {
        return ['enabled' => $this->spamEnabled, 'greylisting' => $this->greylisting, 'junk_score' => $this->junkScore, 'reject_score' => $this->rejectScore];
    }

    public function ask(string $action): void
    {
        $this->authorizeAdmin();
        abort_unless(in_array($action, ['dns', 'setup', 'teardown'], true), 400);
        if ($action === 'dns') {
            $this->validate(['ttl' => ['integer', 'min:60', 'max:604800'], 'hostmaster' => ['nullable', 'email']]);
        }
        if ($action === 'setup') {
            $this->validate(['mailHostname' => ['required', 'string', 'max:253'], 'sizeLimit' => ['integer', 'min:1', 'max:200'],
                'junkScore' => ['numeric', 'min:1', 'max:50'], 'rejectScore' => ['numeric', 'min:2', 'max:100', 'gt:junkScore']],
                ['rejectScore.gt' => __('Refusing must take a higher score than filing as Junk.')]);
        }
        $this->action = $action;
        $this->reset('preview', 'error');
        try {
            $this->preview = $this->run(true);
        } catch (AgentException $e) {
            report($e);
            $this->error = $e->isPermanent() || in_array($e->getCode(), [422, 500], true) ? $e->detail() : __('The host agent is not reachable.');
        }
        Flux::modal('settings-change')->show();
    }

    public function apply(): void
    {
        $this->authorizeAdmin();
        abort_unless($this->action && $this->preview, 422);
        $this->error = null;
        try {
            $res = $this->run(false);
        } catch (AgentException $e) {
            report($e);
            $this->error = $e->isPermanent() || in_array($e->getCode(), [422, 500], true) ? $e->detail() : __('The host agent is not reachable.');

            return;
        }
        $meta = match ($this->action) {
            'dns' => $this->dnsSettings(),
            'setup' => ['hostname' => $this->mailHostname, 'cert_domain' => $this->certDomain, 'size_limit_mb' => $this->sizeLimit, 'spam' => $this->spamSettings(), 'srs' => $this->srs],
            'teardown' => [],
        };
        AuditLogger::record(['dns' => 'dns.settings_changed', 'setup' => 'mail.setup', 'teardown' => 'mail.teardown'][$this->action], null, $meta + ['status' => $res['status'] ?? null]);
        Flux::modal('settings-change')->close();
        Flux::toast(variant: 'success', text: __('Saved.'));
        $this->reset('action', 'preview');
    }

    public function with(): array
    {
        $this->authorizeAdmin();
        $mail = null;
        try {
            $mail = $this->mailOn ? app(AgentClient::class)->mailOverview() : null;
        } catch (AgentException $e) {
            report($e);
        }

        return ['mail' => $mail, 'httpsSites' => Domain::where('https', true)->orderBy('domain')->pluck('domain')->all()];
    }

    private function authorizeAdmin(): void
    {
        abort_unless(Auth::user()?->isAdmin(), 403);
    }
};
?>

<div class="flex h-full w-full max-w-4xl flex-1 flex-col gap-6">
    <flux:heading size="xl">{{ __('Mail & DNS settings') }}</flux:heading>

    <flux:card class="space-y-4">
        <flux:heading size="lg">{{ __('DNS hosting') }}</flux:heading>
        @if (! $dnsOn)
            <flux:callout variant="warning" icon="exclamation-triangle">{{ __('DNS hosting is not enabled on the agent (start it with --dns).') }}</flux:callout>
        @else
            <flux:text>{{ __('The name servers every hosted zone lists. Glue addresses are needed when a name server is inside a zone hosted here (ns1.example.com for example.com); register the same addresses at that domain\'s registrar.') }}</flux:text>
            @foreach ($nameservers as $i => $ns)
                <div class="grid grid-cols-12 items-end gap-2" wire:key="ns-{{ $i }}">
                    <flux:input wire:model="nameservers.{{ $i }}.host" class="col-span-5 font-mono" :label="$i === 0 ? __('Name server') : null" placeholder="ns{{ $i + 1 }}.example.net" />
                    <flux:input wire:model="nameservers.{{ $i }}.ipv4" class="col-span-3 font-mono" :label="$i === 0 ? __('Glue IPv4') : null" />
                    <flux:input wire:model="nameservers.{{ $i }}.ipv6" class="col-span-3 font-mono" :label="$i === 0 ? __('Glue IPv6') : null" />
                    <flux:button class="col-span-1" icon="x-mark" variant="ghost" wire:click="removeNameserver({{ $i }})" :disabled="count($nameservers) <= 1" />
                </div>
            @endforeach
            <div><flux:button size="sm" icon="plus" wire:click="addNameserver">{{ __('Add name server') }}</flux:button></div>
            <div class="grid grid-cols-2 gap-3">
                <flux:input wire:model="ipv4" class="font-mono" :label="__('Server IPv4')" :description="__('New zones point their site records here')" />
                <flux:input wire:model="ipv6" class="font-mono" :label="__('Server IPv6')" />
                <flux:input wire:model="hostmaster" type="email" :label="__('Hostmaster address')" :description="__('Contact in the SOA record')" />
                <flux:input wire:model="ttl" type="number" min="60" :label="__('Default TTL (seconds)')" />
            </div>
            <flux:textarea wire:model="secondaries" rows="2" class="font-mono" :label="__('Secondary servers (IP addresses)')" :description="__('Allowed to transfer zones and notified of changes.')" />
            <div><flux:button variant="primary" wire:click="ask('dns')">{{ __('Review and save') }}</flux:button></div>
        @endif
    </flux:card>

    <flux:card class="space-y-4">
        <flux:heading size="lg">{{ __('Mail') }}</flux:heading>
        @if (! $mailOn)
            <flux:callout variant="warning" icon="exclamation-triangle">{{ __('Mail is not enabled on the agent (start it with --mail).') }}</flux:callout>
        @else
            @if ($mail['setup']['enabled'] ?? false)
                <flux:badge color="green">{{ __('Set up (Dovecot :v); :n mail domain(s)', ['v' => $mail['dovecot_version'] ?? '?', 'n' => count($mail['domains'] ?? [])]) }}</flux:badge>
            @else
                <flux:text>{{ __('Setting up configures Postfix (receiving on 25, sending on 465/587 with login), Dovecot (IMAP/POP3, mail in each account\'s home) and DKIM signing. Original Postfix settings are kept and restored when mail is turned off.') }}</flux:text>
            @endif
            <div class="grid grid-cols-2 gap-3">
                <flux:input wire:model="mailHostname" class="font-mono" :label="__('Mail host name')" placeholder="mail.example.net" :description="__('What mail programs and other servers connect to; its reverse DNS should match.')" />
                <flux:select wire:model="certDomain" :label="__('Certificate')" :description="__('A site whose HTTPS certificate covers the host name')">
                    <flux:select.option value="">{{ __('Self-signed (clients warn)') }}</flux:select.option>
                    @foreach ($httpsSites as $d)
                        <flux:select.option :value="$d">{{ $d }}</flux:select.option>
                    @endforeach
                </flux:select>
                <flux:input wire:model="sizeLimit" type="number" min="1" max="200" :label="__('Message size limit (MB)')" />
            </div>
            <flux:separator />
            <flux:heading>{{ __('Spam filtering') }}</flux:heading>
            @if (! ($mail['spam_available'] ?? false) && ! $spamEnabled)
                <flux:callout icon="information-circle" data-test="spam-unavailable">{{ __('Not available: :p', ['p' => $mail['spam_problem'] ?? __('rspamd is not installed')]) }}</flux:callout>
            @else
                <flux:text size="sm">{{ __('rspamd scores every message. Spam is filed into each mailbox\'s Junk folder; very likely spam is refused. Greylisting asks unknown, doubtful senders to retry a few minutes later, which real mail servers do.') }}</flux:text>
                <flux:switch wire:model.live="spamEnabled" :label="__('Filter spam')" />
                @if ($spamEnabled)
                    <div class="grid grid-cols-3 gap-3">
                        <flux:switch wire:model="greylisting" :label="__('Greylisting')" />
                        <flux:input wire:model="junkScore" type="number" step="0.5" min="1" max="50" :label="__('Junk from score')" />
                        <flux:input wire:model="rejectScore" type="number" step="0.5" min="2" max="100" :label="__('Refuse from score')" />
                    </div>
                @endif
            @endif
            <flux:separator />
            <flux:heading>{{ __('Forwarded mail') }}</flux:heading>
            @if ($mail['srs_available'] ?? false)
                <flux:switch wire:model="srs" :label="__('Rewrite the sender of forwarded mail (SRS)')" :description="__('Mail forwarded to other providers then passes their SPF check; bounces still reach the original sender.')" />
            @else
                <flux:text size="sm" class="text-zinc-500" data-test="srs-unavailable">{{ __('Forwarded mail can fail SPF at other providers. Install postsrsd (version 2) to rewrite its sender.') }}</flux:text>
            @endif
            @if (! ($mail['sieve_available'] ?? true))
                <flux:text size="sm" class="text-zinc-500">{{ __('Filters and vacation answers need Dovecot\'s Sieve plugin (package dovecot-sieve); install it and save these settings again.') }}</flux:text>
            @endif
            <div class="flex gap-2">
                <flux:button variant="primary" wire:click="ask('setup')">{{ ($mail['setup']['enabled'] ?? false) ? __('Review and save') : __('Set up mail') }}</flux:button>
                @if ($mail['setup']['enabled'] ?? false)
                    <flux:button variant="danger" wire:click="ask('teardown')" :disabled="! empty($mail['domains'])" :title="! empty($mail['domains']) ? __('Turn mail off for every domain first') : null">{{ __('Turn mail off') }}</flux:button>
                @endif
            </div>
        @endif
    </flux:card>

    <flux:modal name="settings-change" class="max-w-2xl">
        <div class="space-y-4">
            <flux:heading size="lg">{{ match ($action) { 'dns' => __('Save DNS settings'), 'setup' => __('Set up mail'), 'teardown' => __('Turn mail off'), default => '' } }}</flux:heading>
            @if ($preview)
                <ol class="list-decimal space-y-1 ps-5 text-sm">
                    @foreach ($preview['steps'] ?? [] as $s)
                        <li>{{ $s }}</li>
                    @endforeach
                </ol>
                @foreach ($preview['notes'] ?? [] as $n)
                    <flux:callout icon="information-circle">{{ $n }}</flux:callout>
                @endforeach
            @endif
            @if ($error)
                <flux:callout variant="danger" icon="exclamation-triangle"><pre class="whitespace-pre-wrap text-xs">{{ $error }}</pre></flux:callout>
            @endif
            <div class="flex justify-end gap-2">
                <flux:modal.close><flux:button variant="ghost">{{ __('Cancel') }}</flux:button></flux:modal.close>
                @if ($preview)
                    <flux:button :variant="$action === 'teardown' ? 'danger' : 'primary'" wire:click="apply">{{ __('Apply') }}</flux:button>
                @endif
            </div>
        </div>
    </flux:modal>
</div>
