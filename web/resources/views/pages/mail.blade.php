<?php

use App\Models\User;
use App\Hosting\PlanLimits;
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
 * E-mail for a site's domain: mailboxes (stored in the owning account's
 * home), forwarders and catch-all, and the DNS records mail needs. Owners
 * manage their domains; admins any. Passwords are shown once.
 */
new #[Title('Mail')] class extends Component {
    #[Url]
    public string $domain = '';

    public string $newLocal = '';
    public int $newQuota = 1024;

    public ?string $quotaFor = null;
    public int $quota = 0;

    public ?string $deleting = null;
    public string $confirmAddress = '';

    /** the mailbox whose filters and vacation answer are being edited */
    public ?string $filtersFor = null;
    /** @var list<array{field: string, header: string, match: string, value: string, action: string, target: string}> */
    public array $filters = [];
    public bool $vacationOn = false;
    public string $vacationSubject = '';
    public string $vacationBody = '';
    public string $vacationStart = '';
    public string $vacationEnd = '';
    public int $vacationDays = 1;

    public ?string $aliasOriginal = null; // '' = new alias
    public string $aliasLocal = '';
    public string $aliasTo = '';

    /** domain-level action awaiting confirmation: enable | disable */
    public ?string $action = null;
    public ?array $preview = null;

    /** @var array{address: string, password: string}|null shown once */
    public ?array $revealed = null;
    public ?array $checks = null;
    public ?string $error = null;

    /** @return list<string> */
    public function domains(): array
    {
        $q = Domain::query()->whereIn('status', ['active', 'updating']);
        if (! Auth::user()->isAdmin()) {
            $q->where('owner_id', Auth::id());
        }

        return $q->orderBy('domain')->pluck('domain')->all();
    }

    public function mount(): void
    {
        $list = $this->domains();
        if (! in_array($this->domain, $list, true)) {
            $this->domain = $list[0] ?? '';
        }
    }

    public function updatedDomain(): void
    {
        $this->reset('checks', 'error', 'revealed');
    }

    private function authorizeDomain(): Domain
    {
        abort_unless($this->domain !== '' && in_array($this->domain, $this->domains(), true), 403);

        return Domain::where('domain', $this->domain)->firstOrFail();
    }

    private function domainOwner(): ?User
    {
        return Domain::where('domain', $this->domain)->first()?->owner;
    }

    private function agentError(AgentException $e): string
    {
        report($e);

        return $e->isPermanent() || in_array($e->getCode(), [422, 500, 502], true) ? $e->detail() : __('The host agent is not reachable.');
    }

    private function mailView(): ?array
    {
        try {
            return app(AgentClient::class)->mailDomain($this->domain);
        } catch (AgentException $e) {
            if ($e->getCode() === 404) {
                return null;
            }
            throw $e;
        }
    }

    private function audit(string $event, array $meta = []): void
    {
        AuditLogger::record($event, $this->authorizeDomain()->owner, ['domain' => $this->domain] + $meta);
    }

    // ---- turning mail on and off ----

    public function ask(string $action): void
    {
        $this->authorizeDomain();
        abort_unless(in_array($action, ['enable', 'disable'], true), 400);
        $this->action = $action;
        $this->reset('preview', 'error');
        try {
            $agent = app(AgentClient::class);
            $this->preview = $action === 'enable' ? $agent->enableMailDomain($this->domain, true) : $agent->disableMailDomain($this->domain, true);
        } catch (AgentException $e) {
            $this->error = $this->agentError($e);
        }
        Flux::modal('mail-action')->show();
    }

    public function applyAction(): void
    {
        $this->authorizeDomain();
        abort_unless($this->action && $this->preview, 422);
        $this->error = null;
        try {
            $agent = app(AgentClient::class);
            $this->action === 'enable' ? $agent->enableMailDomain($this->domain) : $agent->disableMailDomain($this->domain);
        } catch (AgentException $e) {
            $this->error = $this->agentError($e);

            return;
        }
        $this->audit($this->action === 'enable' ? 'mail.domain_enabled' : 'mail.domain_disabled');
        Flux::modal('mail-action')->close();
        Flux::toast(variant: 'success', text: $this->action === 'enable' ? __('Mail is on for :d.', ['d' => $this->domain]) : __('Mail is off for :d.', ['d' => $this->domain]));
        $this->reset('action', 'preview', 'checks');
    }

    // ---- mailboxes ----

    public function createMailbox(): void
    {
        $this->authorizeDomain();
        $this->newLocal = strtolower(trim($this->newLocal));
        $this->validate([
            'newLocal' => ['required', 'string', 'max:64', 'regex:/^[a-z0-9]([a-z0-9._-]{0,62}[a-z0-9])?$/', 'not_regex:/\.\./'],
            'newQuota' => ['integer', 'min:0', 'max:1048576'],
        ], ['newLocal.regex' => __('Use lowercase letters, digits, dots, hyphens or underscores.')]);
        $this->error = null;
        $owner = $this->domainOwner();
        if ($why = PlanLimits::mailboxQuotaRefusal($owner, $this->newQuota)) {
            $this->addError('newQuota', $why);

            return;
        }
        try {
            if ($this->error = app(PlanLimits::class)->refusal($owner, 'mailboxes')) {
                return;
            }
            $res = app(AgentClient::class)->createMailbox($this->domain, $this->newLocal, $this->newQuota);
        } catch (AgentException $e) {
            $this->error = $this->agentError($e);

            return;
        }
        $this->audit('mail.mailbox_created', ['address' => $this->newLocal.'@'.$this->domain, 'quota_mb' => $this->newQuota]);
        $this->reveal($this->newLocal.'@'.$this->domain, $res['password'] ?? '');
        $this->reset('newLocal');
    }

    private function passwordRecentlyConfirmed(): bool
    {
        $at = (int) session('auth.password_confirmed_at', 0);

        return $at > 0 && time() - $at < (int) config('auth.password_timeout', 10800);
    }

    public function resetPassword(string $local): mixed
    {
        $this->authorizeDomain();
        // a stolen session must not quietly obtain mailbox credentials
        if (! $this->passwordRecentlyConfirmed()) {
            session()->put('url.intended', route('mail', ['domain' => $this->domain]));

            return $this->redirectRoute('password.confirm');
        }
        $this->error = null;
        try {
            $res = app(AgentClient::class)->resetMailboxPassword($this->domain, $local);
        } catch (AgentException $e) {
            $this->error = $this->agentError($e);

            return null;
        }
        $this->audit('mail.password_reset', ['address' => $local.'@'.$this->domain]);
        $this->reveal($local.'@'.$this->domain, $res['password'] ?? '');

        return null;
    }

    private function reveal(string $address, string $password): void
    {
        $this->revealed = ['address' => $address, 'password' => $password];
        Flux::modal('mail-password')->show();
    }

    public function forgetPassword(): void
    {
        $this->revealed = null;
        Flux::modal('mail-password')->close();
    }

    public function editQuota(string $local): void
    {
        $this->authorizeDomain();
        $box = collect($this->mailView()['mailboxes'] ?? [])->firstWhere('local', $local);
        abort_unless($box, 404);
        $this->quotaFor = $local;
        $this->quota = $box['quota_mb'];
        $this->resetErrorBag();
        Flux::modal('mail-quota')->show();
    }

    public function saveQuota(): void
    {
        $this->authorizeDomain();
        $this->validate(['quota' => ['integer', 'min:0', 'max:1048576']]);
        if ($why = PlanLimits::mailboxQuotaRefusal($this->domainOwner(), $this->quota)) {
            $this->addError('quota', $why);

            return;
        }
        $this->error = null;
        try {
            app(AgentClient::class)->updateMailbox($this->domain, $this->quotaFor, $this->quota);
        } catch (AgentException $e) {
            $this->error = $this->agentError($e);

            return;
        }
        $this->audit('mail.mailbox_updated', ['address' => $this->quotaFor.'@'.$this->domain, 'quota_mb' => $this->quota]);
        Flux::modal('mail-quota')->close();
        $this->quotaFor = null;
    }

    public function askDelete(string $local): void
    {
        $this->authorizeDomain();
        $this->deleting = $local;
        $this->reset('confirmAddress', 'error');
        Flux::modal('mail-delete')->show();
    }

    public function deleteMailbox(): void
    {
        $this->authorizeDomain();
        $address = $this->deleting.'@'.$this->domain;
        $this->resetErrorBag();
        if ($this->confirmAddress !== $address) {
            $this->addError('confirmAddress', __('Type the address to confirm.'));

            return;
        }
        $this->error = null;
        try {
            app(AgentClient::class)->deleteMailbox($this->domain, $this->deleting);
        } catch (AgentException $e) {
            $this->error = $this->agentError($e);

            return;
        }
        $this->audit('mail.mailbox_deleted', ['address' => $address]);
        Flux::modal('mail-delete')->close();
        Flux::toast(variant: 'success', text: __(':a and its mail were deleted.', ['a' => $address]));
        $this->reset('deleting', 'confirmAddress');
    }

    // ---- filters and vacation answer (Sieve) ----

    public function editFilters(string $local): void
    {
        $this->authorizeDomain();
        $box = collect($this->mailView()['mailboxes'] ?? [])->firstWhere('local', $local);
        abort_unless($box, 404);
        $this->filtersFor = $local;
        $this->filters = array_map(fn ($f) => ['field' => $f['field'], 'header' => $f['header'] ?? '', 'match' => $f['match'], 'value' => $f['value'],
            'action' => $f['action'], 'target' => $f['target'] ?? ''], $box['filters'] ?? []);
        $v = $box['vacation'] ?? null;
        $this->vacationOn = (bool) ($v['enabled'] ?? false);
        $this->vacationSubject = $v['subject'] ?? __('Out of office');
        $this->vacationBody = $v['body'] ?? '';
        $this->vacationStart = $v['start'] ?? '';
        $this->vacationEnd = $v['end'] ?? '';
        $this->vacationDays = $v['days'] ?? 1;
        $this->resetErrorBag();
        $this->error = null;
        Flux::modal('mail-filters')->show();
    }

    public function addFilter(): void
    {
        $this->filters[] = ['field' => 'subject', 'header' => '', 'match' => 'contains', 'value' => '', 'action' => 'move', 'target' => ''];
    }

    public function removeFilter(int $i): void
    {
        unset($this->filters[$i]);
        $this->filters = array_values($this->filters);
    }

    public function saveFilters(): void
    {
        $this->authorizeDomain();
        abort_unless($this->filtersFor !== null, 422);
        $this->validate([
            'filters' => ['array', 'max:50'],
            'filters.*.field' => ['required', 'in:from,to,subject,header'],
            'filters.*.header' => ['required_if:filters.*.field,header', 'nullable', 'regex:/^[A-Za-z0-9-]{1,64}$/'],
            'filters.*.match' => ['required', 'in:contains,is,not_contains'],
            'filters.*.value' => ['required', 'string', 'max:200'],
            'filters.*.action' => ['required', 'in:move,forward,copy,discard'],
            'filters.*.target' => ['exclude_if:filters.*.action,discard', 'required', 'string', 'max:254'],
            'vacationSubject' => ['exclude_unless:vacationOn,true', 'nullable', 'string', 'max:200'],
            'vacationBody' => ['exclude_unless:vacationOn,true', 'required', 'string', 'max:4000'],
            'vacationStart' => ['exclude_unless:vacationOn,true', 'nullable', 'date_format:Y-m-d'],
            'vacationEnd' => ['exclude_unless:vacationOn,true', 'nullable', 'date_format:Y-m-d', 'after_or_equal:vacationStart'],
            'vacationDays' => ['exclude_unless:vacationOn,true', 'integer', 'min:1', 'max:30'],
        ], [], ['filters.*.value' => __('value'), 'filters.*.target' => __('folder or address'), 'vacationBody' => __('message')]);
        $filters = array_map(fn ($f) => array_filter([
            'field' => $f['field'], 'header' => $f['field'] === 'header' ? trim($f['header']) : '', 'match' => $f['match'], 'value' => trim($f['value']),
            'action' => $f['action'], 'target' => $f['action'] === 'discard' ? '' : trim($f['target']),
        ], fn ($v) => $v !== ''), $this->filters);
        $vacation = $this->vacationOn ? array_filter(['enabled' => true, 'subject' => trim($this->vacationSubject), 'body' => $this->vacationBody,
            'start' => $this->vacationStart, 'end' => $this->vacationEnd, 'days' => $this->vacationDays], fn ($v) => $v !== '') : null;
        $this->error = null;
        try {
            app(AgentClient::class)->setMailFilters($this->domain, $this->filtersFor, $filters, $vacation);
        } catch (AgentException $e) {
            $this->error = $this->agentError($e);

            return;
        }
        $this->audit('mail.filters_changed', ['address' => $this->filtersFor.'@'.$this->domain, 'filters' => count($filters), 'vacation' => $this->vacationOn]);
        Flux::modal('mail-filters')->close();
        Flux::toast(variant: 'success', text: __('Filters saved.'));
        $this->filtersFor = null;
    }

    // ---- forwarders ----

    public function editAlias(string $local = ''): void
    {
        $this->authorizeDomain();
        $alias = collect($this->mailView()['aliases'] ?? [])->firstWhere('local', $local);
        $this->aliasOriginal = $alias ? $local : '';
        $this->aliasLocal = $alias['local'] ?? '';
        $this->aliasTo = implode("\n", $alias['to'] ?? []);
        $this->resetErrorBag();
        $this->error = null;
        Flux::modal('mail-alias')->show();
    }

    private function saveAliases(array $aliases, array $meta): bool
    {
        $this->error = null;
        try {
            app(AgentClient::class)->setMailAliases($this->domain, $aliases);
        } catch (AgentException $e) {
            $this->error = $this->agentError($e);

            return false;
        }
        $this->audit('mail.aliases_changed', $meta);

        return true;
    }

    public function saveAlias(): void
    {
        $this->authorizeDomain();
        $this->aliasLocal = strtolower(trim($this->aliasLocal));
        $this->validate([
            'aliasLocal' => ['required', 'string', 'max:64', 'regex:/^(\*|[a-z0-9]([a-z0-9._-]{0,62}[a-z0-9])?)$/'],
            'aliasTo' => ['required', 'string', 'max:5000'],
        ]);
        $to = array_values(array_filter(array_map('trim', preg_split('/[\s,;]+/', strtolower($this->aliasTo)))));
        $aliases = collect($this->mailView()['aliases'] ?? [])->reject(fn ($a) => $a['local'] === $this->aliasOriginal || $a['local'] === $this->aliasLocal)
            ->push(['local' => $this->aliasLocal, 'to' => $to])->values()->all();
        if ($this->saveAliases($aliases, ['alias' => $this->aliasLocal, 'to' => $to])) {
            Flux::modal('mail-alias')->close();
            $this->aliasOriginal = null;
        }
    }

    public function deleteAlias(string $local): void
    {
        $this->authorizeDomain();
        $aliases = collect($this->mailView()['aliases'] ?? [])->reject(fn ($a) => $a['local'] === $local)->values()->all();
        $this->saveAliases($aliases, ['alias' => $local, 'removed' => true]);
    }

    // ---- the site's aliases ----

    public function setAliasMail(bool $enabled): void
    {
        $this->authorizeDomain();
        $this->error = null;
        try {
            $res = app(AgentClient::class)->setMailAliasDomains($this->domain, $enabled);
        } catch (AgentException $e) {
            $this->error = $this->agentError($e);

            return;
        }
        $this->audit('mail.alias_domains_changed', ['enabled' => $enabled]);
        Flux::toast(variant: 'success', text: $enabled ? __('The aliases of :d now receive mail.', ['d' => $this->domain]) : __('The aliases of :d no longer receive mail.', ['d' => $this->domain]));
        foreach ($res['notes'] ?? [] as $note) {
            Flux::toast(text: $note);
        }
    }

    public function check(): void
    {
        $this->authorizeDomain();
        try {
            $this->checks = app(AgentClient::class)->mailCheck($this->domain);
        } catch (AgentException $e) {
            $this->error = $this->agentError($e);
        }
    }

    public function with(): array
    {
        $view = null;
        $overview = null;
        $agentError = null;
        if ($this->domain !== '') {
            $this->authorizeDomain();
            try {
                $overview = app(AgentClient::class)->mailOverview();
                $view = $this->mailView();
            } catch (AgentException $e) {
                if ($e->getCode() !== 503) {
                    report($e);
                }
                $agentError = $e->getCode() === 503 ? __('Mail is not enabled on the agent (start it with --mail).') : __('The host agent is not reachable.');
            }
        }

        return ['view' => $view, 'setup' => $overview['setup'] ?? null, 'sieve' => $overview['sieve_available'] ?? false,
            'domainList' => $this->domains(), 'agentError' => $agentError];
    }
};
?>

@php
    $human = fn (int $b) => $b >= 1073741824 ? round($b / 1073741824, 1).' GB' : ($b >= 1048576 ? round($b / 1048576, 1).' MB' : round($b / 1024).' KB');
    $recordValue = fn (array $r) => match ($r['type']) { 'MX' => ($r['priority'] ?? 0).' '.$r['value'], default => $r['value'] };
    $fullName = fn (array $r) => $r['name'] === '@' ? $domain : $r['name'].'.'.$domain;
@endphp

<div class="flex h-full w-full flex-1 flex-col gap-4">
    <flux:heading size="xl">{{ __('Mail') }}</flux:heading>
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
        @if ($error)
            <flux:callout variant="danger" icon="exclamation-triangle"><pre class="whitespace-pre-wrap text-xs">{{ $error }}</pre></flux:callout>
        @endif
        @if ($agentError)
            <flux:callout variant="warning" icon="exclamation-triangle">{{ $agentError }}</flux:callout>
        @elseif (! ($setup['enabled'] ?? false))
            <flux:callout icon="information-circle">{{ __('Mail is not set up on this server yet: an administrator sets it up in Mail & DNS settings.') }}</flux:callout>
        @elseif (! $view)
            <flux:card class="space-y-3">
                <flux:heading>{{ __('Mail is off for :d', ['d' => $domain]) }}</flux:heading>
                <flux:text>{{ __('Turn it on to create mailboxes and forwarders. Mail is stored in the account\'s home and counts toward its disk space.') }}</flux:text>
                <div><flux:button variant="primary" icon="envelope" wire:click="ask('enable')">{{ __('Turn on mail for :d', ['d' => $domain]) }}</flux:button></div>
            </flux:card>
        @else
            <flux:card class="space-y-1">
                <flux:heading>{{ __('Connection settings for mail programs') }}</flux:heading>
                <flux:text size="sm">{{ __('Server for incoming and outgoing mail: :h. User name: the full address.', ['h' => $view['hostname']]) }}</flux:text>
                @if (($view['server_host'] ?? $view['hostname']) === $view['hostname'] && Auth::user()->isAdmin())
                    <flux:text size="sm" class="text-zinc-500">{{ __('To let clients use mail.:d instead, give the site a certificate that covers mail.:d (HTTPS settings on the Domains page).', ['d' => $domain]) }}</flux:text>
                @endif
                <flux:text size="sm">{{ __('IMAP: port 993 (SSL/TLS). POP3: port 995 (SSL/TLS). Sending (SMTP): port 465 (SSL/TLS) or 587 (STARTTLS), with login.') }}</flux:text>
                <flux:text size="sm">{{ __('Messages up to :n MB. Sub-addresses work: name+anything@:d arrives in name@:d.', ['n' => $view['size_limit_mb'], 'd' => $domain]) }}</flux:text>
                @if (! empty($view['webmail_url']))
                    <flux:text size="sm">{{ __('Webmail:') }} <flux:link :href="$view['webmail_url']" target="_blank" data-test="webmail-link">{{ $view['webmail_url'] }}</flux:link> {{ __('(sign in with the full address)') }}</flux:text>
                @endif
            </flux:card>

            <flux:heading size="lg">{{ __('Mailboxes') }}</flux:heading>
            <form wire:submit="createMailbox" class="flex flex-wrap items-end gap-3">
                <flux:input.group :label="__('New mailbox')" class="max-w-sm">
                    <flux:input wire:model="newLocal" placeholder="info" />
                    <flux:input.group.suffix>{{ '@'.$domain }}</flux:input.group.suffix>
                </flux:input.group>
                <flux:input type="number" wire:model="newQuota" :label="__('Quota (MB, 0 = none)')" min="0" class="max-w-40" />
                <flux:button type="submit" variant="primary" icon="plus">{{ __('Create') }}</flux:button>
            </form>
            @error('newLocal') <flux:text class="text-red-600">{{ $message }}</flux:text> @enderror
            <flux:table>
                <flux:table.columns>
                    <flux:table.column>{{ __('Address') }}</flux:table.column>
                    <flux:table.column>{{ __('Used') }}</flux:table.column>
                    <flux:table.column></flux:table.column>
                </flux:table.columns>
                <flux:table.rows>
                    @forelse ($view['mailboxes'] as $m)
                        @php
                            $used = $m['used_bytes'] ?? null;
                            $pct = $m['quota_mb'] > 0 && $used !== null ? min(100, (int) round($used * 100 / ($m['quota_mb'] * 1048576))) : null;
                        @endphp
                        <flux:table.row :key="$m['local']" data-test="mailbox">
                            <flux:table.cell class="font-mono">
                                {{ $m['address'] }}
                                @if (! empty($m['vacation']['enabled']))
                                    <flux:badge size="sm" color="amber">{{ __('vacation answer') }}</flux:badge>
                                @endif
                                @if (! empty($m['filters']))
                                    <flux:badge size="sm">{{ trans_choice(':n filter|:n filters', count($m['filters']), ['n' => count($m['filters'])]) }}</flux:badge>
                                @endif
                            </flux:table.cell>
                            <flux:table.cell class="min-w-48">
                                <div class="text-sm">{{ $used !== null ? $human($used) : '?' }} {{ $m['quota_mb'] > 0 ? __('of :q', ['q' => $human($m['quota_mb'] * 1048576)]) : __('(no quota)') }}</div>
                                @if ($pct !== null)
                                    <div class="mt-1 h-1.5 w-full rounded bg-zinc-200 dark:bg-zinc-700"><div class="h-1.5 rounded {{ $pct >= 90 ? 'bg-red-500' : ($pct >= 75 ? 'bg-amber-500' : 'bg-green-500') }}" style="width: {{ $pct }}%"></div></div>
                                @endif
                            </flux:table.cell>
                            <flux:table.cell>
                                <div class="flex justify-end gap-2">
                                    <flux:button size="sm" wire:click="resetPassword('{{ $m['local'] }}')">{{ __('New password') }}</flux:button>
                                    <flux:button size="sm" wire:click="editQuota('{{ $m['local'] }}')">{{ __('Quota') }}</flux:button>
                                    @if ($sieve)
                                        <flux:button size="sm" wire:click="editFilters('{{ $m['local'] }}')">{{ __('Filters') }}</flux:button>
                                    @endif
                                    <flux:button size="sm" variant="danger" wire:click="askDelete('{{ $m['local'] }}')">{{ __('Delete') }}</flux:button>
                                </div>
                            </flux:table.cell>
                        </flux:table.row>
                    @empty
                        <flux:table.row><flux:table.cell colspan="3">{{ __('No mailboxes yet.') }}</flux:table.cell></flux:table.row>
                    @endforelse
                </flux:table.rows>
            </flux:table>

            <div class="flex items-end justify-between">
                <flux:heading size="lg">{{ __('Forwarders') }}</flux:heading>
                <flux:button icon="plus" wire:click="editAlias('')">{{ __('Add forwarder') }}</flux:button>
            </div>
            <flux:table>
                <flux:table.rows>
                    @forelse ($view['aliases'] as $a)
                        <flux:table.row :key="'a-'.$a['local']" data-test="alias">
                            <flux:table.cell class="font-mono">{{ $a['local'] === '*' ? __('everything else (catch-all)') : $a['local'].'@'.$domain }}</flux:table.cell>
                            <flux:table.cell class="font-mono text-xs">→ {{ implode(', ', $a['to']) }}</flux:table.cell>
                            <flux:table.cell>
                                <div class="flex justify-end gap-2">
                                    <flux:button size="sm" wire:click="editAlias('{{ $a['local'] }}')">{{ __('Edit') }}</flux:button>
                                    <flux:button size="sm" variant="danger" wire:click="deleteAlias('{{ $a['local'] }}')" wire:confirm="{{ __('Delete this forwarder?') }}">{{ __('Delete') }}</flux:button>
                                </div>
                            </flux:table.cell>
                        </flux:table.row>
                    @empty
                        <flux:table.row><flux:table.cell>{{ __('No forwarders.') }}</flux:table.cell></flux:table.row>
                    @endforelse
                </flux:table.rows>
            </flux:table>

            @if (! empty($view['site_aliases']))
                <div class="space-y-2" data-test="alias-mail">
                    <flux:heading size="lg">{{ __('Mail for the site\'s aliases') }}</flux:heading>
                    <flux:text size="sm">{{ __('The same mailboxes and forwarders at :a: mail to info@:first arrives in info@:d. Mail is still sent from @:d.', ['a' => implode(', ', $view['site_aliases']), 'first' => $view['site_aliases'][0], 'd' => $domain]) }}</flux:text>
                    @if ($view['alias_mail'])
                        <flux:button size="sm" wire:click="setAliasMail(false)">{{ __('Stop receiving mail for the aliases') }}</flux:button>
                        @foreach ($view['alias_zones'] ?? [] as $z)
                            <flux:text size="sm" class="font-mono">
                                {{ $z['domain'] }}:
                                @foreach ($z['records'] as $r)
                                    {{ $r['type'] }} {{ $r['type'] === 'MX' ? $r['priority'].' ' : '' }}{{ $r['value'] }}@if (! $loop->last); @endif
                                @endforeach
                                <span class="font-sans text-zinc-500">{{ $z['zone_hosted'] ? __('(published here)') : __('(publish where its DNS is hosted)') }}</span>
                            </flux:text>
                        @endforeach
                    @else
                        <flux:button size="sm" wire:click="setAliasMail(true)">{{ __('Receive mail for the aliases') }}</flux:button>
                    @endif
                </div>
            @endif

            <div class="flex items-end justify-between">
                <flux:heading size="lg">{{ __('DNS records for mail') }}</flux:heading>
                <flux:button size="sm" icon="magnifying-glass" wire:click="check">{{ __('Check public DNS') }}</flux:button>
            </div>
            <flux:text size="sm">
                {{ $view['zone_hosted'] ? __('This server hosts the zone of :d: these records are published automatically. A record of your own with the same name and type (on the DNS page) replaces the panel\'s.', ['d' => $domain]) : __('Publish these records where the DNS of :d is hosted:', ['d' => $domain]) }}
            </flux:text>
            <flux:table>
                <flux:table.rows>
                    @foreach ($view['records'] as $r)
                        <flux:table.row data-test="mail-record">
                            <flux:table.cell class="font-mono text-xs">{{ $fullName($r) }}</flux:table.cell>
                            <flux:table.cell>{{ $r['type'] }}</flux:table.cell>
                            <flux:table.cell class="max-w-lg"><flux:input :value="$recordValue($r)" readonly copyable size="sm" class="font-mono text-xs" /></flux:table.cell>
                        </flux:table.row>
                    @endforeach
                </flux:table.rows>
            </flux:table>
            @if ($checks)
                <div class="space-y-1" data-test="mail-checks">
                    @foreach ($checks as $c)
                        <div class="flex items-start gap-2 text-sm">
                            <flux:badge size="sm" :color="$c['ok'] ? 'green' : 'amber'">{{ $c['name'] }}</flux:badge>
                            <span>{{ $c['detail'] }}</span>
                        </div>
                    @endforeach
                </div>
            @endif

            @if (! $view['mailboxes'])
                <div><flux:button size="sm" variant="danger" wire:click="ask('disable')">{{ __('Turn off mail for :d', ['d' => $domain]) }}</flux:button></div>
            @endif
        @endif
    @endif

    <flux:modal name="mail-action" class="max-w-2xl">
        <div class="space-y-4">
            <flux:heading size="lg">{{ $action === 'enable' ? __('Turn on mail for :d', ['d' => $domain]) : __('Turn off mail for :d', ['d' => $domain]) }}</flux:heading>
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
            <div class="flex justify-end gap-2">
                <flux:modal.close><flux:button variant="ghost">{{ __('Cancel') }}</flux:button></flux:modal.close>
                @if ($preview)
                    <flux:button :variant="$action === 'disable' ? 'danger' : 'primary'" wire:click="applyAction">{{ __('Apply') }}</flux:button>
                @endif
            </div>
        </div>
    </flux:modal>

    <flux:modal name="mail-password" class="max-w-lg" :dismissible="false" :closable="false">
        @if ($revealed)
            <div class="space-y-4" data-test="mail-password">
                <flux:heading size="lg">{{ __('Password for :a', ['a' => $revealed['address']]) }}</flux:heading>
                <flux:callout variant="warning" icon="key">{{ __('Copy it now. It is not stored anywhere and cannot be shown again; you can only set a new one.') }}</flux:callout>
                <flux:input :value="$revealed['password']" readonly copyable class="font-mono" :label="__('Password')" />
                <div class="flex justify-end"><flux:button variant="primary" wire:click="forgetPassword">{{ __('I have saved it') }}</flux:button></div>
            </div>
        @endif
    </flux:modal>

    <flux:modal name="mail-quota" class="max-w-md">
        <form wire:submit="saveQuota" class="space-y-4">
            <flux:heading size="lg">{{ __('Quota for :a', ['a' => $quotaFor.'@'.$domain]) }}</flux:heading>
            <flux:input type="number" wire:model="quota" :label="__('MB (0 = no quota)')" min="0" />
            <div class="flex justify-end gap-2">
                <flux:modal.close><flux:button variant="ghost">{{ __('Cancel') }}</flux:button></flux:modal.close>
                <flux:button type="submit" variant="primary">{{ __('Save') }}</flux:button>
            </div>
        </form>
    </flux:modal>

    <flux:modal name="mail-delete" class="max-w-md">
        <form wire:submit="deleteMailbox" class="space-y-4">
            <flux:heading size="lg">{{ __('Delete :a', ['a' => $deleting.'@'.$domain]) }}</flux:heading>
            <flux:callout variant="danger" icon="exclamation-triangle">{{ __('All mail in it is deleted. This cannot be undone.') }}</flux:callout>
            <flux:input wire:model="confirmAddress" :label="__('Type :a to confirm', ['a' => $deleting.'@'.$domain])" />
            @if ($error)
                <flux:callout variant="danger" icon="exclamation-triangle">{{ $error }}</flux:callout>
            @endif
            <div class="flex justify-end gap-2">
                <flux:modal.close><flux:button variant="ghost">{{ __('Cancel') }}</flux:button></flux:modal.close>
                <flux:button type="submit" variant="danger">{{ __('Delete') }}</flux:button>
            </div>
        </form>
    </flux:modal>

    <flux:modal name="mail-filters" class="max-w-3xl">
        <form wire:submit="saveFilters" class="space-y-4">
            <flux:heading size="lg">{{ __('Filters for :a', ['a' => $filtersFor.'@'.$domain]) }}</flux:heading>
            <flux:text size="sm">{{ __('Applied to arriving mail in order; the first that matches decides. Spam goes to Junk before any filter runs.') }}</flux:text>
            @foreach ($filters as $i => $f)
                <div class="grid grid-cols-12 items-start gap-2" wire:key="filter-{{ $i }}" data-test="filter-row">
                    <flux:select wire:model.live="filters.{{ $i }}.field" class="col-span-2">
                        <flux:select.option value="from">{{ __('From') }}</flux:select.option>
                        <flux:select.option value="to">{{ __('To / Cc') }}</flux:select.option>
                        <flux:select.option value="subject">{{ __('Subject') }}</flux:select.option>
                        <flux:select.option value="header">{{ __('Header…') }}</flux:select.option>
                    </flux:select>
                    @if ($f['field'] === 'header')
                        <flux:input wire:model="filters.{{ $i }}.header" class="col-span-2 font-mono" placeholder="List-Id" />
                    @endif
                    <flux:select wire:model="filters.{{ $i }}.match" class="col-span-2">
                        <flux:select.option value="contains">{{ __('contains') }}</flux:select.option>
                        <flux:select.option value="is">{{ __('is') }}</flux:select.option>
                        <flux:select.option value="not_contains">{{ __('does not contain') }}</flux:select.option>
                    </flux:select>
                    <flux:input wire:model="filters.{{ $i }}.value" class="{{ $f['field'] === 'header' ? 'col-span-2' : 'col-span-3' }}" />
                    <flux:select wire:model.live="filters.{{ $i }}.action" class="col-span-2">
                        <flux:select.option value="move">{{ __('move to folder') }}</flux:select.option>
                        <flux:select.option value="forward">{{ __('forward to') }}</flux:select.option>
                        <flux:select.option value="copy">{{ __('send a copy to') }}</flux:select.option>
                        <flux:select.option value="discard">{{ __('delete') }}</flux:select.option>
                    </flux:select>
                    @if ($f['action'] !== 'discard')
                        <flux:input wire:model="filters.{{ $i }}.target" class="{{ $f['field'] === 'header' ? 'col-span-1' : 'col-span-2' }}" :placeholder="$f['action'] === 'move' ? 'Receipts' : 'me@example.net'" />
                    @endif
                    <flux:button class="col-span-1" icon="x-mark" variant="ghost" wire:click="removeFilter({{ $i }})" />
                    @foreach (['header', 'value', 'target'] as $k)
                        @error('filters.'.$i.'.'.$k) <flux:text class="col-span-12 text-red-600">{{ $message }}</flux:text> @enderror
                    @endforeach
                </div>
            @endforeach
            <div><flux:button size="sm" icon="plus" wire:click="addFilter">{{ __('Add filter') }}</flux:button></div>
            <flux:separator />
            <flux:switch wire:model.live="vacationOn" :label="__('Vacation answer')" />
            @if ($vacationOn)
                <flux:text size="sm">{{ __('Answers each sender once per period; mailing lists, automatic mail and spam get no answer.') }}</flux:text>
                <flux:input wire:model="vacationSubject" :label="__('Subject')" />
                <flux:textarea wire:model="vacationBody" rows="4" :label="__('Message')" />
                <div class="grid grid-cols-3 gap-3">
                    <flux:input type="date" wire:model="vacationStart" :label="__('From (optional)')" />
                    <flux:input type="date" wire:model="vacationEnd" :label="__('Until (optional)')" />
                    <flux:input type="number" min="1" max="30" wire:model="vacationDays" :label="__('Answer a sender again after (days)')" />
                </div>
            @endif
            @if ($error)
                <flux:callout variant="danger" icon="exclamation-triangle"><pre class="whitespace-pre-wrap text-xs">{{ $error }}</pre></flux:callout>
            @endif
            <div class="flex justify-end gap-2">
                <flux:modal.close><flux:button variant="ghost">{{ __('Cancel') }}</flux:button></flux:modal.close>
                <flux:button type="submit" variant="primary">{{ __('Save') }}</flux:button>
            </div>
        </form>
    </flux:modal>

    <flux:modal name="mail-alias" class="max-w-lg">
        <form wire:submit="saveAlias" class="space-y-4">
            <flux:heading size="lg">{{ $aliasOriginal ? __('Edit forwarder') : __('New forwarder') }}</flux:heading>
            <flux:input.group :label="__('Address')">
                <flux:input wire:model="aliasLocal" placeholder="sales" />
                <flux:input.group.suffix>{{ '@'.$domain }}</flux:input.group.suffix>
            </flux:input.group>
            <flux:text size="sm">{{ __('Use * for a catch-all: mail to any address without a mailbox or forwarder of its own. To keep a copy in a mailbox of the same name, include its address.') }}</flux:text>
            <flux:textarea wire:model="aliasTo" rows="3" class="font-mono" :label="__('Deliver to (one address per line)')" />
            @if ($error)
                <flux:callout variant="danger" icon="exclamation-triangle">{{ $error }}</flux:callout>
            @endif
            <div class="flex justify-end gap-2">
                <flux:modal.close><flux:button variant="ghost">{{ __('Cancel') }}</flux:button></flux:modal.close>
                <flux:button type="submit" variant="primary">{{ __('Save') }}</flux:button>
            </div>
        </form>
    </flux:modal>
</div>
