<?php

use App\Audit\AuditLogger;
use App\Models\Domain;
use App\Services\Agent\AgentClient;
use App\Services\Agent\AgentException;
use Flux\Flux;
use Illuminate\Support\Facades\Auth;
use Livewire\Attributes\Title;
use Livewire\Attributes\Url;
use Livewire\Component;

/**
 * DNS zones served by this server, per site domain. Owners manage their
 * domains' zones; admins any. The agent writes the zone, checks it with
 * BIND's own checker and reloads BIND; name server and mail records are
 * maintained by the panel.
 */
new #[Title('DNS')] class extends Component {
    #[Url]
    public string $domain = '';

    public ?string $editingId = null; // '' = new record
    public string $rName = '';
    public string $rType = 'A';
    public string $rValue = '';
    public int $rTtl = 0;
    public int $rPriority = 10;
    public int $rWeight = 0;
    public int $rPort = 0;
    public int $rFlags = 0;
    public string $rTag = 'issue';

    /** zone-level action awaiting confirmation: create | delete | dnssec-on | dnssec-off */
    public ?string $action = null;
    public ?array $preview = null;
    public bool $withDnssec = false;
    public string $confirmName = '';
    public ?string $error = null;

    /** @return \Illuminate\Support\Collection<int, Domain> the sites whose zones this user may manage */
    private function sites()
    {
        $q = Domain::query()->whereIn('status', ['active', 'updating']);
        if (! Auth::user()->isAdmin()) {
            $q->where('owner_id', Auth::id());
        }

        return $q->orderBy('domain')->get(['id', 'domain', 'aliases', 'owner_id']);
    }

    /** @return list<string> site domains, each followed by its aliases (their zones belong to the site) */
    public function domains(): array
    {
        return $this->sites()->flatMap(fn ($d) => [$d->domain, ...($d->aliases ?? [])])->values()->all();
    }

    public function mount(): void
    {
        $list = $this->domains();
        if (! in_array($this->domain, $list, true)) {
            $this->domain = $list[0] ?? '';
        }
    }

    /** The site the selected zone belongs to (for an alias: the site serving it). */
    private function authorizeDomain(): Domain
    {
        $site = $this->domain === '' ? null : $this->sites()
            ->first(fn ($d) => $d->domain === $this->domain || in_array($this->domain, $d->aliases ?? [], true));
        abort_unless($site !== null, 403);

        return $site->loadMissing('owner');
    }

    private function agentError(AgentException $e): string
    {
        report($e);

        return $e->isPermanent() || $e->getCode() === 422 || $e->getCode() === 500 ? $e->detail() : __('The host agent is not reachable.');
    }

    private function zone(): ?array
    {
        try {
            return app(AgentClient::class)->dnsZone($this->domain);
        } catch (AgentException $e) {
            if ($e->getCode() === 404) {
                return null;
            }
            throw $e;
        }
    }

    // ---- zone-level actions (preview, then apply) ----

    public function ask(string $action): void
    {
        $this->authorizeDomain();
        abort_unless(in_array($action, ['create', 'delete', 'dnssec-on', 'dnssec-off'], true), 400);
        $this->action = $action;
        $this->reset('preview', 'error', 'confirmName');
        try {
            $this->preview = $this->run(true);
        } catch (AgentException $e) {
            $this->error = $this->agentError($e);
        }
        Flux::modal('zone-action')->show();
    }

    private function run(bool $dryRun): array
    {
        $agent = app(AgentClient::class);

        return match ($this->action) {
            'create' => $agent->createZone($this->domain, $this->withDnssec, $dryRun),
            'delete' => $agent->deleteZone($this->domain, $dryRun),
            'dnssec-on' => $agent->setDnssec($this->domain, true, $dryRun),
            'dnssec-off' => $agent->setDnssec($this->domain, false, $dryRun),
        };
    }

    public function applyAction(): void
    {
        $site = $this->authorizeDomain();
        abort_unless($this->action && $this->preview, 422);
        $this->resetErrorBag();
        if ($this->action === 'delete' && $this->confirmName !== $this->domain) {
            $this->addError('confirmName', __('Type the domain name to confirm.'));

            return;
        }
        $this->error = null;
        try {
            $res = $this->run(false);
        } catch (AgentException $e) {
            $this->error = $this->agentError($e);

            return;
        }
        $event = ['create' => 'dns.zone_created', 'delete' => 'dns.zone_deleted', 'dnssec-on' => 'dns.dnssec_enabled', 'dnssec-off' => 'dns.dnssec_disabled'][$this->action];
        AuditLogger::record($event, $site->owner, ['domain' => $this->domain, 'status' => $res['status'] ?? null]);
        Flux::modal('zone-action')->close();
        Flux::toast(variant: 'success', text: __('Done: :s', ['s' => $res['status'] ?? 'ok']));
        $this->reset('action', 'preview', 'confirmName', 'withDnssec');
    }

    // ---- records ----

    public function edit(string $id = ''): void
    {
        $this->authorizeDomain();
        $this->resetErrorBag();
        $this->error = null;
        $r = collect($this->zone()['records'] ?? [])->firstWhere('id', $id) ?? [];
        $this->editingId = $id;
        $this->rName = $r['name'] ?? '';
        $this->rType = $r['type'] ?? 'A';
        $this->rValue = $r['value'] ?? '';
        $this->rTtl = $r['ttl'] ?? 0;
        $this->rPriority = $r['priority'] ?? 10;
        $this->rWeight = $r['weight'] ?? 0;
        $this->rPort = $r['port'] ?? 0;
        $this->rFlags = $r['flags'] ?? 0;
        $this->rTag = $r['tag'] ?? 'issue';
        Flux::modal('record')->show();
    }

    private function saveRecords(array $records, string $event, array $meta): bool
    {
        $site = $this->authorizeDomain();
        $this->error = null;
        try {
            app(AgentClient::class)->setZoneRecords($this->domain, $records);
        } catch (AgentException $e) {
            $this->error = $this->agentError($e);

            return false;
        }
        AuditLogger::record($event, $site->owner, ['domain' => $this->domain] + $meta);

        return true;
    }

    public function saveRecord(): void
    {
        $this->authorizeDomain();
        $this->validate([
            'rName' => ['nullable', 'string', 'max:253'],
            'rType' => ['required', 'in:A,AAAA,CNAME,MX,TXT,SRV,CAA,NS'],
            'rValue' => ['required', 'string', 'max:4000'],
            'rTtl' => ['integer', 'min:0', 'max:604800'],
            'rPriority' => ['integer', 'min:0', 'max:65535'],
            'rWeight' => ['integer', 'min:0', 'max:65535'],
            'rPort' => ['integer', 'min:0', 'max:65535'],
        ]);
        $rec = ['id' => $this->editingId ?: '', 'name' => $this->rName === '' ? '@' : $this->rName, 'type' => $this->rType, 'value' => $this->rValue, 'ttl' => $this->rTtl];
        if (in_array($this->rType, ['MX', 'SRV'], true)) {
            $rec['priority'] = $this->rPriority;
        }
        if ($this->rType === 'SRV') {
            $rec += ['weight' => $this->rWeight, 'port' => $this->rPort];
        }
        if ($this->rType === 'CAA') {
            $rec += ['flags' => $this->rFlags, 'tag' => $this->rTag];
        }
        $records = collect($this->zone()['records'] ?? []);
        $records = $this->editingId ? $records->map(fn ($r) => $r['id'] === $this->editingId ? $rec : $r) : $records->push($rec);
        if ($this->saveRecords($records->values()->all(), $this->editingId ? 'dns.record_updated' : 'dns.record_added', ['name' => $rec['name'], 'type' => $rec['type'], 'value' => mb_substr($rec['value'], 0, 200)])) {
            Flux::modal('record')->close();
            Flux::toast(variant: 'success', text: __('Record saved; the zone was reloaded.'));
            $this->editingId = null;
        }
    }

    public function deleteRecord(string $id): void
    {
        $this->authorizeDomain();
        $records = collect($this->zone()['records'] ?? []);
        $gone = $records->firstWhere('id', $id);
        abort_unless($gone, 404);
        if ($this->saveRecords($records->reject(fn ($r) => $r['id'] === $id)->values()->all(), 'dns.record_deleted', ['name' => $gone['name'], 'type' => $gone['type']])) {
            Flux::toast(variant: 'success', text: __('Record deleted.'));
        }
    }

    public function with(): array
    {
        $zone = null;
        $overview = null;
        $agentError = null;
        if ($this->domain !== '') {
            $this->authorizeDomain();
            try {
                $overview = app(AgentClient::class)->dnsOverview();
                $zone = $this->zone();
            } catch (AgentException $e) {
                if ($e->getCode() !== 503) {
                    report($e);
                }
                $agentError = $e->getCode() === 503 ? __('DNS hosting is not enabled on the agent (start it with --dns).') : __('The host agent is not reachable.');
            }
        }

        return ['zone' => $zone, 'configured' => $overview['configured'] ?? false, 'domainList' => $this->domains(), 'agentError' => $agentError,
            'nameservers' => collect($overview['settings']['nameservers'] ?? [])->pluck('host')->all()];
    }
};
?>

@php
    $show = function (array $r): string {
        return match ($r['type']) {
            'MX' => ($r['priority'] ?? 0).' '.$r['value'],
            'SRV' => ($r['priority'] ?? 0).' '.($r['weight'] ?? 0).' '.($r['port'] ?? 0).' '.$r['value'],
            'CAA' => ($r['flags'] ?? 0).' '.($r['tag'] ?? '').' "'.$r['value'].'"',
            default => $r['value'],
        };
    };
@endphp

<div class="flex h-full w-full flex-1 flex-col gap-4">
    <x-page-header icon="globe-europe-africa" :title="__('DNS')" />
    @if (! $domainList)
        <flux:text>{{ __('You have no sites yet.') }}</flux:text>
    @else
        @if (count($domainList) > 1)
            <flux:select wire:model.live="domain" :label="__('Domain')" class="max-w-xs">
                @foreach ($domainList as $d)
                    <flux:select.option :value="$d">{{ $d }}</flux:select.option>
                @endforeach
            </flux:select>
        @endif
        @if ($agentError)
            <flux:callout variant="warning" icon="exclamation-triangle">{{ $agentError }}</flux:callout>
        @elseif (! $zone)
            <flux:card class="space-y-3">
                <flux:heading>{{ __(':d is not served by this server', ['d' => $domain]) }}</flux:heading>
                @if (! $configured)
                    <flux:text>{{ __('An administrator has not set this server\'s name servers yet (Mail & DNS settings).') }}</flux:text>
                @else
                    <flux:text>{{ __('Host the DNS here and the panel keeps the site\'s and the mail records up to date. Afterwards, set the name servers at the domain\'s registrar to: :ns', ['ns' => implode(', ', $nameservers)]) }}</flux:text>
                    <flux:checkbox wire:model="withDnssec" :label="__('Sign the zone with DNSSEC')" />
                    <div><flux:button variant="primary" icon="plus" wire:click="ask('create')">{{ __('Host DNS for :d', ['d' => $domain]) }}</flux:button></div>
                @endif
            </flux:card>
        @else
            <flux:card class="space-y-2">
                <div class="flex flex-wrap items-center justify-between gap-2">
                    <flux:text>{{ __('Name servers to set at the registrar:') }} <span class="font-mono">{{ implode(', ', $zone['nameservers']) }}</span></flux:text>
                    <flux:text size="sm">{{ __('Serial :s', ['s' => $zone['serial']]) }}</flux:text>
                </div>
                <div class="flex flex-wrap items-center gap-2">
                    @if ($zone['dnssec'])
                        <flux:badge color="green">DNSSEC</flux:badge>
                        <flux:button size="sm" wire:click="ask('dnssec-off')">{{ __('Turn DNSSEC off') }}</flux:button>
                    @else
                        <flux:button size="sm" wire:click="ask('dnssec-on')">{{ __('Turn DNSSEC on') }}</flux:button>
                    @endif
                    <flux:button size="sm" variant="danger" wire:click="ask('delete')">{{ __('Stop hosting this zone') }}</flux:button>
                </div>
                @if ($zone['dnssec'])
                    @if (! empty($zone['ds']))
                        <flux:text size="sm">{{ __('Give this DS record to the registrar:') }}</flux:text>
                        @foreach ($zone['ds'] as $ds)
                            <flux:input :value="$ds" readonly copyable class="font-mono text-xs" data-test="ds-record" />
                        @endforeach
                    @elseif (! empty($zone['ds_note']))
                        <flux:text size="sm">{{ $zone['ds_note'] }}</flux:text>
                    @endif
                @endif
            </flux:card>

            @if ($error)
                <flux:callout variant="danger" icon="exclamation-triangle"><pre class="whitespace-pre-wrap text-xs">{{ $error }}</pre></flux:callout>
            @endif

            <div class="flex items-end justify-between">
                <flux:heading size="lg">{{ __('Records') }}</flux:heading>
                <flux:button variant="primary" icon="plus" wire:click="edit('')">{{ __('Add record') }}</flux:button>
            </div>
            <flux:table>
                <flux:table.columns>
                    <flux:table.column>{{ __('Name') }}</flux:table.column>
                    <flux:table.column>{{ __('Type') }}</flux:table.column>
                    <flux:table.column>{{ __('Value') }}</flux:table.column>
                    <flux:table.column>{{ __('TTL') }}</flux:table.column>
                    <flux:table.column></flux:table.column>
                </flux:table.columns>
                <flux:table.rows>
                    @foreach ($zone['managed'] as $r)
                        <flux:table.row data-test="managed-record">
                            <flux:table.cell class="font-mono">{{ $r['name'] }}</flux:table.cell>
                            <flux:table.cell>{{ $r['type'] }}</flux:table.cell>
                            <flux:table.cell class="max-w-md truncate font-mono text-xs" :title="$show($r)">{{ $show($r) }}</flux:table.cell>
                            <flux:table.cell>{{ __('default') }}</flux:table.cell>
                            <flux:table.cell><flux:badge size="sm" :title="__('Maintained by the panel; a record of your own with the same name and type replaces it')">{{ ['mail' => __('mail'), 'acme' => __('certificate check'), 'nameservers' => __('name servers')][$r['managed']] ?? $r['managed'] }}</flux:badge></flux:table.cell>
                        </flux:table.row>
                    @endforeach
                    @forelse ($zone['records'] as $r)
                        <flux:table.row :key="$r['id']" data-test="record">
                            <flux:table.cell class="font-mono">{{ $r['name'] }}</flux:table.cell>
                            <flux:table.cell>{{ $r['type'] }}</flux:table.cell>
                            <flux:table.cell class="max-w-md truncate font-mono text-xs" :title="$show($r)">{{ $show($r) }}</flux:table.cell>
                            <flux:table.cell>{{ ($r['ttl'] ?? 0) ?: __('default') }}</flux:table.cell>
                            <flux:table.cell>
                                <div class="flex justify-end gap-2">
                                    <flux:button size="sm" wire:click="edit('{{ $r['id'] }}')">{{ __('Edit') }}</flux:button>
                                    <flux:button size="sm" variant="danger" wire:click="deleteRecord('{{ $r['id'] }}')" wire:confirm="{{ __('Delete this record?') }}">{{ __('Delete') }}</flux:button>
                                </div>
                            </flux:table.cell>
                        </flux:table.row>
                    @empty
                        <flux:table.row>
                            <flux:table.cell colspan="5">{{ __('No records of your own yet.') }}</flux:table.cell>
                        </flux:table.row>
                    @endforelse
                </flux:table.rows>
            </flux:table>
        @endif
    @endif

    <flux:modal name="record" class="max-w-xl">
        <form wire:submit="saveRecord" class="space-y-4">
            <flux:heading size="lg">{{ $editingId ? __('Edit record') : __('New record') }}</flux:heading>
            <div class="grid grid-cols-3 gap-3">
                <flux:input wire:model="rName" class="col-span-2 font-mono" :label="__('Name')" placeholder="@" :description="__('@ is :d itself; www, *.dev, _dmarc…', ['d' => $domain])" />
                <flux:select wire:model.live="rType" :label="__('Type')">
                    @foreach (['A', 'AAAA', 'CNAME', 'MX', 'TXT', 'SRV', 'CAA', 'NS'] as $t)
                        <flux:select.option :value="$t">{{ $t }}</flux:select.option>
                    @endforeach
                </flux:select>
            </div>
            @if (in_array($rType, ['MX', 'SRV'], true))
                <div class="grid grid-cols-3 gap-3">
                    <flux:input type="number" wire:model="rPriority" :label="__('Priority')" min="0" max="65535" />
                    @if ($rType === 'SRV')
                        <flux:input type="number" wire:model="rWeight" :label="__('Weight')" min="0" max="65535" />
                        <flux:input type="number" wire:model="rPort" :label="__('Port')" min="0" max="65535" />
                    @endif
                </div>
            @endif
            @if ($rType === 'CAA')
                <div class="grid grid-cols-2 gap-3">
                    <flux:select wire:model="rFlags" :label="__('Flags')">
                        <flux:select.option value="0">0</flux:select.option>
                        <flux:select.option value="128">128 ({{ __('critical') }})</flux:select.option>
                    </flux:select>
                    <flux:select wire:model="rTag" :label="__('Tag')">
                        <flux:select.option value="issue">issue</flux:select.option>
                        <flux:select.option value="issuewild">issuewild</flux:select.option>
                        <flux:select.option value="iodef">iodef</flux:select.option>
                    </flux:select>
                </div>
            @endif
            @if ($rType === 'TXT')
                <flux:textarea wire:model="rValue" rows="3" class="font-mono" :label="__('Text')" :description="__('Without quotes; long values are split for you.')" />
            @else
                <flux:input wire:model="rValue" class="font-mono" :label="__('Value')" :description="match ($rType) {
                    'A' => __('An IPv4 address'), 'AAAA' => __('An IPv6 address'), 'CAA' => __('e.g. letsencrypt.org'),
                    default => __('A full host name such as mail.example.com, or @ for :d', ['d' => $domain]) }" />
            @endif
            <flux:input type="number" wire:model="rTtl" :label="__('TTL (seconds)')" :description="__('0 = the zone default')" min="0" max="604800" />
            @if ($error)
                <flux:callout variant="danger" icon="exclamation-triangle"><pre class="whitespace-pre-wrap text-xs">{{ $error }}</pre></flux:callout>
            @endif
            <div class="flex justify-end gap-2">
                <flux:modal.close><flux:button variant="ghost">{{ __('Cancel') }}</flux:button></flux:modal.close>
                <flux:button type="submit" variant="primary">{{ __('Save') }}</flux:button>
            </div>
        </form>
    </flux:modal>

    <flux:modal name="zone-action" class="max-w-2xl">
        <div class="space-y-4">
            <flux:heading size="lg">{{ match ($action) {
                'create' => __('Host DNS for :d', ['d' => $domain]), 'delete' => __('Stop hosting :d', ['d' => $domain]),
                'dnssec-on' => __('Turn DNSSEC on'), 'dnssec-off' => __('Turn DNSSEC off'), default => '' } }}</flux:heading>
            @if ($preview)
                <ol class="list-decimal space-y-1 ps-5 text-sm">
                    @foreach ($preview['steps'] ?? [] as $s)
                        <li>{{ $s }}</li>
                    @endforeach
                </ol>
                @foreach ($preview['notes'] ?? [] as $n)
                    <flux:callout icon="information-circle">{{ $n }}</flux:callout>
                @endforeach
                @if (! empty($preview['config']) && $action === 'create')
                    <details><summary class="cursor-pointer text-sm">{{ __('Zone file') }}</summary><pre class="mt-2 max-h-64 overflow-auto rounded bg-zinc-100 p-2 text-xs dark:bg-zinc-900">{{ $preview['config'] }}</pre></details>
                @endif
                @if ($action === 'delete')
                    <flux:input wire:model="confirmName" :label="__('Type :d to confirm', ['d' => $domain])" />
                @endif
            @endif
            @if ($error)
                <flux:callout variant="danger" icon="exclamation-triangle"><pre class="whitespace-pre-wrap text-xs">{{ $error }}</pre></flux:callout>
            @endif
            <div class="flex justify-end gap-2">
                <flux:modal.close><flux:button variant="ghost">{{ __('Cancel') }}</flux:button></flux:modal.close>
                @if ($preview)
                    <flux:button :variant="$action === 'delete' ? 'danger' : 'primary'" wire:click="applyAction">{{ __('Apply') }}</flux:button>
                @endif
            </div>
        </div>
    </flux:modal>
</div>
