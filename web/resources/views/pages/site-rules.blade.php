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
 * A site's own web rules: the preferred address (with or without www.),
 * redirects, password-protected folders and custom error pages. Saved as
 * one change: the agent checks the web server accepts it, else nothing
 * changes. Passwords go to the agent once and are only kept as hashes.
 */
new #[Title('Redirects & access')] class extends Component {
    public const ERROR_CODES = ['404' => 'Not found', '403' => 'Forbidden', '401' => 'Password required', '500' => 'Server error', '503' => 'Unavailable'];

    #[Url]
    public string $site = '';

    public bool $loaded = false;
    public string $canonical = '';
    /** @var list<array{from: string, to: string, code: int|string, prefix: bool}> */
    public array $redirects = [];
    /** @var list<array{path: string, realm: string, users: list<array{name: string, password: string, saved: bool}>}> */
    public array $protected = [];
    /** @var array<string, string> */
    public array $errorPages = [];
    public ?string $error = null;
    public bool $hasHttps = false;
    /** Whether Apache reads the site's .htaccess files (administrators only; null: not an Apache site). */
    public ?bool $htaccess = null;
    /** @var list<string> other sites where it is on */
    public array $htaccessElsewhere = [];

    /** @return list<string> */
    public function sites(): array
    {
        $q = Domain::query();
        if (! Auth::user()->isAdmin()) {
            $q->where('owner_id', Auth::id());
        }

        return $q->orderBy('domain')->pluck('domain')->all();
    }

    public function mount(): void
    {
        $sites = $this->sites();
        if (! in_array($this->site, $sites, true)) {
            $this->site = $sites[0] ?? '';
        }
        $this->load();
    }

    public function updatedSite(): void
    {
        $this->authorizeSite();
        $this->load();
    }

    private function authorizeSite(): void
    {
        abort_unless($this->site !== '' && in_array($this->site, $this->sites(), true), 403);
    }

    private function load(): void
    {
        $this->loaded = false;
        $this->error = null;
        $this->htaccess = null;
        $this->htaccessElsewhere = [];
        $this->resetErrorBag();
        if ($this->site === '') {
            return;
        }
        try {
            $all = collect(app(AgentClient::class)->domains());
            $rec = $all->firstWhere('domain', $this->site);
        } catch (AgentException $e) {
            $this->error = $e->isPermanent() ? $e->detail() : __('The host agent is not reachable.');

            return;
        }
        $rules = $rec['rules'] ?? [];
        $this->hasHttps = ! empty($rec['https']);
        $this->canonical = $rules['canonical'] ?? '';
        $this->redirects = collect($rules['redirects'] ?? [])->map(fn ($r) => ['from' => $r['from'], 'to' => $r['to'], 'code' => (string) $r['code'], 'prefix' => (bool) ($r['prefix'] ?? false)])->all();
        $this->protected = collect($rules['protected'] ?? [])->map(fn ($p) => [
            'path' => $p['path'], 'realm' => $p['realm'],
            'users' => collect($p['users'])->map(fn ($u) => ['name' => $u['name'], 'password' => '', 'saved' => true])->all(),
        ])->all();
        $this->errorPages = array_fill_keys(array_keys(self::ERROR_CODES), '');
        foreach ($rules['error_pages'] ?? [] as $code => $page) {
            $this->errorPages[(string) $code] = $page;
        }
        if (Auth::user()->isAdmin() && ($rec['web_server'] ?? '') === 'apache') {
            $this->htaccess = (bool) ($rec['htaccess'] ?? false);
            $this->htaccessElsewhere = $all->where('htaccess', true)->pluck('domain')->reject(fn ($d) => $d === $this->site)->sort()->values()->all();
        }
        $this->loaded = true;
    }

    /** Applied at once, apart from the form: what is being typed there stays. */
    public function setHtaccess(bool $on): void
    {
        abort_unless(Auth::user()->isAdmin(), 403);
        $this->authorizeSite();
        $this->error = null;
        try {
            app(AgentClient::class)->setHtaccess($this->site, $on);
        } catch (AgentException $e) {
            if (! $e->isPermanent()) {
                report($e);
            }
            $this->error = $e->isPermanent() ? $e->detail() : __('The host agent is not reachable.');
            Flux::toast(variant: 'danger', text: $this->error);

            return;
        }
        $this->htaccess = $on;
        AuditLogger::record('site.htaccess', Domain::where('domain', $this->site)->first()?->owner, ['domain' => $this->site, 'on' => $on]);
        Flux::toast(variant: 'success', text: $on ? __('Apache now reads the .htaccess files of :d.', ['d' => $this->site]) : __('Apache no longer reads the .htaccess files of :d.', ['d' => $this->site]));
    }

    public function addRedirect(): void
    {
        $this->redirects[] = ['from' => '', 'to' => '', 'code' => '301', 'prefix' => false];
    }

    public function removeRedirect(int $i): void
    {
        unset($this->redirects[$i]);
        $this->redirects = array_values($this->redirects);
    }

    public function addFolder(): void
    {
        $this->protected[] = ['path' => '', 'realm' => 'Restricted area', 'users' => [['name' => '', 'password' => '', 'saved' => false]]];
    }

    public function removeFolder(int $i): void
    {
        unset($this->protected[$i]);
        $this->protected = array_values($this->protected);
    }

    public function addUser(int $i): void
    {
        $this->protected[$i]['users'][] = ['name' => '', 'password' => '', 'saved' => false];
    }

    public function removeUser(int $i, int $u): void
    {
        unset($this->protected[$i]['users'][$u]);
        $this->protected[$i]['users'] = array_values($this->protected[$i]['users']);
    }

    public function save(): void
    {
        $this->authorizeSite();
        $this->error = null;
        $this->validate([
            'canonical' => 'in:,www,bare',
            'redirects.*.from' => ['required', 'string', 'max:500', 'starts_with:/'],
            'redirects.*.to' => ['required', 'string', 'max:2000'],
            'redirects.*.code' => 'in:301,302',
            'protected.*.path' => ['required', 'string', 'max:500', 'starts_with:/'],
            'protected.*.realm' => ['nullable', 'string', 'max:60'],
            'protected.*.users' => 'array|min:1',
            'protected.*.users.*.name' => ['required', 'string', 'max:64', 'regex:/^[A-Za-z0-9._@-]+$/'],
            'protected.*.users.*.password' => ['nullable', 'string', 'min:8', 'max:72'],
            'errorPages.*' => ['nullable', 'string', 'max:500', 'starts_with:/'],
        ], [], [
            'redirects.*.from' => __('from'), 'redirects.*.to' => __('to'), 'protected.*.path' => __('folder'),
            'protected.*.users.*.name' => __('user name'), 'protected.*.users.*.password' => __('password'), 'errorPages.*' => __('page'),
        ]);
        foreach ($this->protected as $i => $p) {
            foreach ($p['users'] as $u => $user) {
                if (! $user['saved'] && $user['password'] === '') {
                    $this->addError("protected.$i.users.$u.password", __('A new user needs a password.'));

                    return;
                }
            }
        }
        $rules = [
            'canonical' => $this->canonical,
            'redirects' => collect($this->redirects)->map(fn ($r) => ['from' => trim($r['from']), 'to' => trim($r['to']), 'code' => (int) $r['code'], 'prefix' => (bool) $r['prefix']])->values()->all(),
            'protected' => collect($this->protected)->map(fn ($p) => [
                'path' => trim($p['path']), 'realm' => trim((string) $p['realm']),
                'users' => collect($p['users'])->map(fn ($u) => array_filter(['name' => trim($u['name']), 'password' => $u['password']], fn ($v) => $v !== ''))->values()->all(),
            ])->values()->all(),
            'error_pages' => array_filter($this->errorPages, fn ($v) => trim((string) $v) !== ''),
        ];
        try {
            $res = app(AgentClient::class)->setSiteRules($this->site, $rules);
        } catch (AgentException $e) {
            if (! $e->isPermanent()) {
                report($e);
            }
            $this->error = $e->isPermanent() ? $e->detail() : __('The host agent is not reachable.');
            // the message is at the top; the button is at the bottom
            Flux::toast(variant: 'danger', text: $this->error);

            return;
        }
        $owner = Domain::where('domain', $this->site)->first()?->owner;
        AuditLogger::record('site.rules', $owner, [
            'domain' => $this->site, 'canonical' => $this->canonical, 'redirects' => count($rules['redirects']),
            'protected' => collect($rules['protected'])->pluck('path')->all(), 'error_pages' => array_keys($rules['error_pages']),
        ]);
        Flux::toast(variant: 'success', text: ($res['status'] ?? '') === 'unchanged' ? __('Nothing changed.') : __('Saved: the web server uses the new rules.'));
        $this->load();
    }
};
?>

<div class="flex h-full w-full flex-1 flex-col gap-6">
    <div class="flex flex-wrap items-center justify-between gap-3">
        <x-page-header icon="arrows-right-left" :title="__('Redirects & access')" />
        @if (count($this->sites()) > 0)
            <div class="w-64">
                <flux:select wire:model.live="site" :label="__('Site')">
                    @foreach ($this->sites() as $s)
                        <flux:select.option value="{{ $s }}">{{ $s }}</flux:select.option>
                    @endforeach
                </flux:select>
            </div>
        @endif
    </div>

    @if ($site === '')
        <flux:callout icon="information-circle">{{ __('You have no sites yet.') }}</flux:callout>
    @else
        @if ($error)
            <flux:callout variant="danger" icon="exclamation-triangle" data-test="rules-error">{{ $error }}</flux:callout>
        @endif

        @if ($loaded)
        <form wire:submit="save" class="flex flex-col gap-6">
            {{-- preferred address --}}
            <section class="rounded-lg border border-zinc-200 p-4 dark:border-zinc-700">
                <flux:heading size="lg">{{ __('Preferred address') }}</flux:heading>
                <flux:text size="sm" class="mb-3">{{ __('Visitors of the other form are sent to this one (search engines then see one site, not two).') }}</flux:text>
                <flux:radio.group wire:model="canonical">
                    <flux:radio value="" :label="__('Both work')" />
                    <flux:radio value="bare" :label="$site" />
                    <flux:radio value="www" :label="'www.'.$site" />
                </flux:radio.group>
                @if ($hasHttps)
                    <flux:text size="sm" class="mt-2">{{ __('The preferred name must be on the site\'s certificate.') }}</flux:text>
                @endif
            </section>

            {{-- redirects --}}
            <section class="rounded-lg border border-zinc-200 p-4 dark:border-zinc-700">
                <div class="flex items-center justify-between">
                    <flux:heading size="lg">{{ __('Redirects') }}</flux:heading>
                    <flux:button size="sm" icon="plus" wire:click="addRedirect">{{ __('Add redirect') }}</flux:button>
                </div>
                <flux:text size="sm" class="mb-3">{{ __('Send an old address to a new one: a path of this site (/new-page) or another site (https://…).') }}</flux:text>
                @forelse ($redirects as $i => $r)
                    <div class="flex flex-wrap items-end gap-2 border-t border-zinc-100 py-3 dark:border-zinc-800" wire:key="redirect-{{ $i }}">
                        <div class="w-48"><flux:input wire:model="redirects.{{ $i }}.from" :label="__('From')" placeholder="/old-page" /></div>
                        <div class="min-w-64 flex-1"><flux:input wire:model="redirects.{{ $i }}.to" :label="__('To')" placeholder="/new-page" /></div>
                        <div class="w-40">
                            <flux:select wire:model="redirects.{{ $i }}.code" :label="__('Type')">
                                <flux:select.option value="301">{{ __('Permanent (301)') }}</flux:select.option>
                                <flux:select.option value="302">{{ __('Temporary (302)') }}</flux:select.option>
                            </flux:select>
                        </div>
                        <div class="pb-2"><flux:checkbox wire:model="redirects.{{ $i }}.prefix" :label="__('and everything below')" /></div>
                        <flux:button size="sm" variant="ghost" icon="trash" wire:click="removeRedirect({{ $i }})" :aria-label="__('Remove')" />
                    </div>
                @empty
                    <flux:text size="sm" class="text-zinc-500">{{ __('No redirects.') }}</flux:text>
                @endforelse
            </section>

            {{-- protected folders --}}
            <section class="rounded-lg border border-zinc-200 p-4 dark:border-zinc-700">
                <div class="flex items-center justify-between">
                    <flux:heading size="lg">{{ __('Password-protected folders') }}</flux:heading>
                    <flux:button size="sm" icon="plus" wire:click="addFolder">{{ __('Protect a folder') }}</flux:button>
                </div>
                <flux:text size="sm" class="mb-3">{{ __('The browser asks for a user name and password before showing anything in the folder. / protects the whole site.') }}</flux:text>
                @forelse ($protected as $i => $p)
                    <div class="mb-3 rounded-md border border-zinc-100 p-3 dark:border-zinc-800" wire:key="folder-{{ $i }}">
                        <div class="flex flex-wrap items-end gap-2">
                            <div class="w-56"><flux:input wire:model="protected.{{ $i }}.path" :label="__('Folder')" placeholder="/admin" /></div>
                            <div class="w-64"><flux:input wire:model="protected.{{ $i }}.realm" :label="__('Name shown at the prompt')" /></div>
                            <flux:button size="sm" variant="ghost" icon="trash" wire:click="removeFolder({{ $i }})">{{ __('Unprotect') }}</flux:button>
                        </div>
                        @error("protected.$i.users") <flux:text size="sm" class="text-red-600">{{ $message }}</flux:text> @enderror
                        @foreach ($p['users'] as $u => $user)
                            <div class="mt-2 flex flex-wrap items-end gap-2" wire:key="folder-{{ $i }}-user-{{ $u }}">
                                <div class="w-56"><flux:input wire:model="protected.{{ $i }}.users.{{ $u }}.name" :label="$u === 0 ? __('User') : null" :readonly="$user['saved']" /></div>
                                <div class="w-64"><flux:input type="password" wire:model="protected.{{ $i }}.users.{{ $u }}.password" :label="$u === 0 ? __('Password') : null" :placeholder="$user['saved'] ? __('unchanged') : __('at least 8 characters')" autocomplete="new-password" /></div>
                                <flux:button size="sm" variant="ghost" icon="x-mark" wire:click="removeUser({{ $i }}, {{ $u }})" :aria-label="__('Remove user')" />
                            </div>
                        @endforeach
                        <flux:button size="xs" variant="subtle" icon="plus" class="mt-2" wire:click="addUser({{ $i }})">{{ __('Add user') }}</flux:button>
                    </div>
                @empty
                    <flux:text size="sm" class="text-zinc-500">{{ __('No protected folders.') }}</flux:text>
                @endforelse
            </section>

            {{-- error pages --}}
            <section class="rounded-lg border border-zinc-200 p-4 dark:border-zinc-700">
                <flux:heading size="lg">{{ __('Error pages') }}</flux:heading>
                <flux:text size="sm" class="mb-3">{{ __('Your own page for an error instead of the server\'s: a file of the site, like /404.html. Leave empty for the default. PHP apps such as WordPress or Laravel show their own pages.') }}</flux:text>
                <div class="grid gap-3 sm:grid-cols-2">
                    @foreach (self::ERROR_CODES as $code => $label)
                        <flux:input wire:model="errorPages.{{ $code }}" :label="$code.' – '.__($label)" placeholder="/{{ $code }}.html" />
                    @endforeach
                </div>
            </section>

            <div><flux:button type="submit" variant="primary">{{ __('Save') }}</flux:button></div>
        </form>

        @if ($htaccess !== null)
            {{-- .htaccess: administrators of Apache servers --}}
            <section class="rounded-lg border border-zinc-200 p-4 dark:border-zinc-700" data-test="htaccess">
                <div class="flex flex-wrap items-center justify-between gap-3">
                    <div class="flex items-center gap-2">
                        <flux:heading size="lg">{{ __('.htaccess files') }}</flux:heading>
                        <flux:badge size="sm" :color="$htaccess ? 'amber' : 'zinc'">{{ $htaccess ? __('On') : __('Off') }}</flux:badge>
                    </div>
                    @if ($htaccess)
                        <flux:button size="sm" wire:click="setHtaccess(false)" wire:confirm="{{ __('Turn .htaccess files off for :d? Rules the site has in them stop working.', ['d' => $site]) }}">{{ __('Turn off') }}</flux:button>
                    @else
                        <flux:button size="sm" variant="danger" wire:click="setHtaccess(true)" wire:confirm="{{ __('Turn .htaccess files on for :d? Whoever can change this site\'s files could then reach the files of every other site on this server.', ['d' => $site]) }}">{{ __('Turn on') }}</flux:button>
                    @endif
                </div>
                <flux:text size="sm" class="mt-2">{{ __('Only administrators see this. Apache applies .htaccess rules with its own access, which covers every site on this server. Turn this on only when you trust the owner of this site with all the others, and when the settings above are not enough.') }}</flux:text>
                @if ($htaccessElsewhere)
                    <flux:text size="sm" class="mt-2">{{ __('Also on for: :list', ['list' => implode(', ', $htaccessElsewhere)]) }}</flux:text>
                @endif
            </section>
        @endif
        @endif
    @endif
</div>
