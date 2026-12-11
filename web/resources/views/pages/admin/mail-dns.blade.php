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

    public bool $webmail = false;
    public int $webmailPort = 2096;

    public int $defaultPerHour = 0;
    /** @var array<string, string> per account: '' = the default, else recipients per hour (0 = may not send) */
    public array $accountLimits = [];

    /** dns | setup | teardown */
    public ?string $action = null;
    public ?array $preview = null;
    public ?string $error = null;

    public bool $dnsOn = true;
    public bool $mailOn = true;

    /** DNS provider accounts for DNS-01 (null: not available on the agent) */
    public ?array $providers = null;
    public string $providerKind = 'cloudflare';
    public string $providerName = '';
    public string $providerToken = '';
    public string $providerAccessKey = '';
    public string $providerSecret = '';
    public string $routeDomain = '';
    public ?array $routeResult = null;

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
        $this->loadProviders();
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
            $this->defaultPerHour = (int) ($m['limits']['default_per_hour'] ?? 0);
            $this->webmail = (bool) ($m['webmail']['enabled'] ?? false);
            $this->webmailPort = (int) (($m['webmail']['port'] ?? 0) ?: 2096);
            foreach ($m['limits']['accounts'] ?? [] as $user => $n) {
                $this->accountLimits[$user] = (string) $n;
            }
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
            'setup' => $agent->mailSetup(strtolower(trim($this->mailHostname)), $this->certDomain, $this->sizeLimit, $dryRun, $this->spamSettings(), $this->srs, ['enabled' => $this->webmail, 'port' => $this->webmailPort]),
            'teardown' => $agent->mailTeardown($dryRun),
            'limits' => $agent->setMailLimits($this->defaultPerHour, $this->limitOverrides(), $dryRun),
        };
    }

    /** @return array<string, int> */
    private function limitOverrides(): array
    {
        $out = [];
        foreach ($this->accountLimits as $user => $n) {
            if (trim((string) $n) !== '') {
                $out[$user] = (int) $n;
            }
        }
        ksort($out);

        return $out;
    }

    private function spamSettings(): array
    {
        return ['enabled' => $this->spamEnabled, 'greylisting' => $this->greylisting, 'junk_score' => $this->junkScore, 'reject_score' => $this->rejectScore];
    }

    public function ask(string $action): void
    {
        $this->authorizeAdmin();
        abort_unless(in_array($action, ['dns', 'setup', 'teardown', 'limits'], true), 400);
        if ($action === 'limits') {
            $this->validate(['defaultPerHour' => ['integer', 'min:0', 'max:100000'], 'accountLimits.*' => ['nullable', 'integer', 'min:0', 'max:100000']],
                [], ['accountLimits.*' => __('limit')]);
        }
        if ($action === 'dns') {
            $this->validate(['ttl' => ['integer', 'min:60', 'max:604800'], 'hostmaster' => ['nullable', 'email']]);
        }
        if ($action === 'setup') {
            $this->validate(['mailHostname' => ['required', 'string', 'max:253'], 'sizeLimit' => ['integer', 'min:1', 'max:200'],
                'webmailPort' => ['integer', 'min:1024', 'max:65535', 'not_in:8080,8443'],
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
            'setup' => ['hostname' => $this->mailHostname, 'cert_domain' => $this->certDomain, 'size_limit_mb' => $this->sizeLimit, 'spam' => $this->spamSettings(), 'srs' => $this->srs, 'webmail' => ['enabled' => $this->webmail, 'port' => $this->webmailPort]],
            'teardown' => [],
            'limits' => ['default_per_hour' => $this->defaultPerHour, 'accounts' => $this->limitOverrides()],
        };
        AuditLogger::record(['dns' => 'dns.settings_changed', 'setup' => 'mail.setup', 'teardown' => 'mail.teardown', 'limits' => 'mail.limits_changed'][$this->action], null, $meta + ['status' => $res['status'] ?? null]);
        Flux::modal('settings-change')->close();
        Flux::toast(variant: 'success', text: __('Saved.'));
        $this->reset('action', 'preview');
    }

    private function loadProviders(): void
    {
        try {
            $this->providers = app(AgentClient::class)->dnsProviders()['accounts'] ?? [];
        } catch (AgentException $e) {
            $this->providers = null;
        }
    }

    public function addProvider(): void
    {
        $this->authorizeAdmin();
        $this->validate([
            'providerKind' => ['required', 'in:cloudflare,route53'],
            'providerName' => ['required', 'string', 'max:60', 'regex:/^[\pL\pN ._-]+$/u'],
            'providerToken' => ['required_if:providerKind,cloudflare', 'nullable', 'string', 'max:200'],
            'providerAccessKey' => ['required_if:providerKind,route53', 'nullable', 'string', 'max:128'],
            'providerSecret' => ['required_if:providerKind,route53', 'nullable', 'string', 'max:128'],
        ]);
        $secrets = $this->providerKind === 'cloudflare'
            ? ['token' => $this->providerToken]
            : ['access_key' => $this->providerAccessKey, 'secret_key' => $this->providerSecret];
        try {
            $res = app(AgentClient::class)->addDnsProvider($this->providerKind, $this->providerName, $secrets);
        } catch (AgentException $e) {
            report($e);
            $this->addError('providerName', $e->isPermanent() || in_array($e->getCode(), [409, 422], true) ? $e->detail() : __('The host agent is not reachable.'));

            return;
        }
        AuditLogger::record('dns.provider_added', null, ['kind' => $this->providerKind, 'name' => $this->providerName, 'id' => $res['account']['id'] ?? null]);
        $this->reset('providerName', 'providerToken', 'providerAccessKey', 'providerSecret');
        $this->loadProviders();
        Flux::toast(variant: 'success', text: __('Account added.'));
    }

    public function removeProvider(string $id): void
    {
        $this->authorizeAdmin();
        $name = collect($this->providers ?? [])->firstWhere('id', $id)['name'] ?? $id;
        try {
            app(AgentClient::class)->removeDnsProvider($id);
        } catch (AgentException $e) {
            report($e);
            Flux::toast(variant: 'danger', text: $e->detail());

            return;
        }
        AuditLogger::record('dns.provider_removed', null, ['id' => $id, 'name' => $name]);
        $this->loadProviders();
    }

    public function checkRoute(): void
    {
        $this->authorizeAdmin();
        $this->validate(['routeDomain' => ['required', 'string', 'max:253', 'regex:/^(\*\.)?[a-z0-9.-]+\.[a-z]{2,}$/i']]);
        try {
            $this->routeResult = app(AgentClient::class)->dnsRoute(strtolower(ltrim($this->routeDomain, '*.')));
        } catch (AgentException $e) {
            $this->routeResult = ['ok' => false, 'error' => $e->detail()];
        }
    }

    public function with(): array
    {
        $this->authorizeAdmin();
        $mail = null;
        $sending = [];
        try {
            $mail = $this->mailOn ? app(AgentClient::class)->mailOverview() : null;
            if ($mail['setup']['spam']['enabled'] ?? false) {
                $sending = app(AgentClient::class)->mailSending();
            }
        } catch (AgentException $e) {
            report($e);
        }

        return ['mail' => $mail, 'sending' => $sending, 'httpsSites' => Domain::where('https', true)->orderBy('domain')->pluck('domain')->all()];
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

    @if ($providers !== null)
        <flux:card class="space-y-4" data-test="dns-providers">
            <flux:heading size="lg">{{ __('Certificates for domains with DNS elsewhere') }}</flux:heading>
            <flux:text>{{ __('Wildcard certificates (and certificates without port 80) are validated over DNS. For a domain whose DNS is not hosted here, either add a CNAME record at its DNS host from _acme-challenge.DOMAIN to a name starting with _acme-challenge. in a zone hosted here, or add an account of its DNS provider below. The account needs to edit DNS records only (Cloudflare: an API token with Zone:Read and DNS:Edit; Route 53: an IAM user allowed to list hosted zones and change record sets).') }}</flux:text>
            @if (count($providers))
                <ul class="divide-y divide-zinc-200 text-sm dark:divide-zinc-700">
                    @foreach ($providers as $p)
                        <li class="flex items-center justify-between py-2" wire:key="prov-{{ $p['id'] }}">
                            <span><span class="font-medium">{{ $p['name'] }}</span> · {{ $p['kind'] === 'route53' ? 'Route 53' : 'Cloudflare' }}@if (! empty($p['access_key'])) · <span class="font-mono">{{ $p['access_key'] }}</span>@endif</span>
                            <flux:button size="sm" variant="ghost" icon="trash" wire:click="removeProvider('{{ $p['id'] }}')" wire:confirm="{{ __('Remove this account? Certificates that depend on it will fail to renew.') }}">{{ __('Remove') }}</flux:button>
                        </li>
                    @endforeach
                </ul>
            @endif
            <div class="grid gap-3 md:grid-cols-2">
                <flux:select wire:model.live="providerKind" :label="__('Provider')">
                    <flux:select.option value="cloudflare">Cloudflare</flux:select.option>
                    <flux:select.option value="route53">Amazon Route 53</flux:select.option>
                </flux:select>
                <flux:input wire:model="providerName" :label="__('Name')" :placeholder="__('e.g. Main Cloudflare')" />
                @if ($providerKind === 'cloudflare')
                    <flux:input wire:model="providerToken" type="password" class="md:col-span-2" :label="__('API token')" autocomplete="off" />
                @else
                    <flux:input wire:model="providerAccessKey" class="font-mono" :label="__('Access key ID')" autocomplete="off" />
                    <flux:input wire:model="providerSecret" type="password" :label="__('Secret access key')" autocomplete="off" />
                @endif
            </div>
            <div><flux:button variant="primary" wire:click="addProvider">{{ __('Check and add account') }}</flux:button></div>
            <div class="flex items-end gap-2 border-t border-zinc-200 pt-4 dark:border-zinc-700">
                <flux:input wire:model="routeDomain" class="flex-1" :label="__('Check a domain')" placeholder="example.com" />
                <flux:button wire:click="checkRoute">{{ __('Check') }}</flux:button>
            </div>
            @if ($routeResult)
                @if ($routeResult['ok'] ?? false)
                    <flux:callout variant="success" icon="check-circle" data-test="route-ok">{{ __('DNS validation works for :d through :via.', ['d' => $routeResult['domain'], 'via' => $routeResult['via']]) }}</flux:callout>
                @else
                    <flux:callout variant="warning" icon="exclamation-triangle" data-test="route-bad">{{ $routeResult['error'] ?? '' }}</flux:callout>
                @endif
            @endif
        </flux:card>
    @endif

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
            @if (! empty($mail['host_records']))
                <flux:separator />
                <flux:heading>{{ __('Mail sent by sites on this server') }}</flux:heading>
                <flux:text size="sm">{{ __('Mail from PHP\'s mail() and sendmail is signed with the mail domain\'s key, or with the host name\'s key when it comes from ACCOUNT@:h.', ['h' => $mail['setup']['hostname'] ?? '']) }}
                    {{ ! empty($mail['host_zone']) ? __('These records are published in the zone :z, hosted here.', ['z' => $mail['host_zone']]) : __('Publish these records where the DNS of the host name is hosted:') }}</flux:text>
                <flux:table>
                    <flux:table.rows>
                        @foreach ($mail['host_records'] as $r)
                            <flux:table.row data-test="host-record">
                                <flux:table.cell class="font-mono text-xs">{{ $r['name'] }}</flux:table.cell>
                                <flux:table.cell>{{ $r['type'] }}</flux:table.cell>
                                <flux:table.cell class="max-w-md"><flux:input :value="$r['value']" readonly copyable size="sm" class="font-mono text-xs" /></flux:table.cell>
                            </flux:table.row>
                        @endforeach
                    </flux:table.rows>
                </flux:table>
            @endif
            <flux:separator />
            <flux:heading>{{ __('Webmail') }}</flux:heading>
            @if (($mail['webmail_available'] ?? false) || $webmail)
                <flux:text size="sm">{{ __('Roundcube, on its own port of the mail host name with the mail certificate. Mailbox owners sign in with their address and password; mail they send follows the same rules as from a mail program.') }}</flux:text>
                <div class="grid grid-cols-3 items-end gap-3">
                    <flux:switch wire:model.live="webmail" :label="__('Offer webmail')" />
                    @if ($webmail)
                        <flux:input wire:model="webmailPort" type="number" min="1024" max="65535" :label="__('Port')" />
                    @endif
                </div>
                @if (! empty($mail['webmail_url']))
                    <flux:text size="sm">{{ __('Live at') }} <flux:link :href="$mail['webmail_url']" target="_blank" data-test="webmail-url">{{ $mail['webmail_url'] }}</flux:link></flux:text>
                @endif
            @else
                <flux:text size="sm" class="text-zinc-500" data-test="webmail-unavailable">{{ __('Not available: :p', ['p' => $mail['webmail_problem'] ?? __('Roundcube is not installed')]) }}</flux:text>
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

    @if ($mailOn && ($mail['setup']['spam']['enabled'] ?? false))
        <flux:card class="space-y-4" data-test="sending-limits">
            <flux:heading size="lg">{{ __('Sending limits') }}</flux:heading>
            <flux:text size="sm">{{ __('Recipients each hosting account may send to per hour, through its mailboxes or from its sites (PHP mail(), sendmail). Mail beyond the limit is deferred and retried later; an account limited to 0 cannot send at all.') }}</flux:text>
            <flux:input wire:model="defaultPerHour" type="number" min="0" class="max-w-xs" :label="__('Default per account (0 = no limit)')" />
            <flux:table>
                <flux:table.columns>
                    <flux:table.column>{{ __('Account') }}</flux:table.column>
                    <flux:table.column>{{ __('Sent this hour') }}</flux:table.column>
                    <flux:table.column>{{ __('Own limit (empty = default)') }}</flux:table.column>
                </flux:table.columns>
                <flux:table.rows>
                    @foreach ($sending as $a)
                        <flux:table.row :key="'lim-'.$a['user']" data-test="sending-row">
                            <flux:table.cell class="font-mono">{{ $a['user'] }}</flux:table.cell>
                            <flux:table.cell>
                                {{ $a['sent'] >= 0 ? $a['sent'] : '?' }}
                                @if ($a['limit'] === 0)
                                    <flux:badge size="sm" color="red">{{ __('may not send') }}</flux:badge>
                                @elseif ($a['limit'] > 0 && $a['sent'] >= $a['limit'])
                                    <flux:badge size="sm" color="amber">{{ __('limit reached') }}</flux:badge>
                                @elseif ($a['limit'] > 0)
                                    <span class="text-zinc-500">/ {{ $a['limit'] }}</span>
                                @endif
                            </flux:table.cell>
                            <flux:table.cell><flux:input wire:model="accountLimits.{{ $a['user'] }}" type="number" min="0" size="sm" class="max-w-32" /></flux:table.cell>
                        </flux:table.row>
                    @endforeach
                </flux:table.rows>
            </flux:table>
            <div><flux:button variant="primary" wire:click="ask('limits')">{{ __('Review and save') }}</flux:button></div>
        </flux:card>
    @endif

    <flux:modal name="settings-change" class="max-w-2xl">
        <div class="space-y-4">
            <flux:heading size="lg">{{ match ($action) { 'dns' => __('Save DNS settings'), 'setup' => __('Set up mail'), 'teardown' => __('Turn mail off'), 'limits' => __('Save sending limits'), default => '' } }}</flux:heading>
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
