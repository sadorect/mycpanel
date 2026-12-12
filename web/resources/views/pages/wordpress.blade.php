<?php

use App\Audit\AuditLogger;
use App\Enums\DomainStatus;
use App\Hosting\PlanLimits;
use App\Jobs\InstallWordPress;
use App\Models\Domain;
use App\Models\WordPressInstall;
use Flux\Flux;
use Illuminate\Support\Facades\Auth;
use Livewire\Attributes\Title;
use Livewire\Component;

/**
 * One-click WordPress: a database is created for the site's owner and
 * WordPress is installed into the site's empty web folder, as its account.
 */
new #[Title('WordPress')] class extends Component {
    public string $site = '';
    public string $title = '';
    public string $admin = '';
    public string $email = '';
    public ?array $revealed = null;

    /** Own active PHP sites (an admin's: every one). */
    private function sitesQuery()
    {
        $q = Domain::where('status', DomainStatus::Active)->whereNotNull('php_version');
        if (! Auth::user()->isAdmin()) {
            $q->where('owner_id', Auth::id());
        }

        return $q->orderBy('domain');
    }

    public function mount(): void
    {
        $this->site = (string) $this->sitesQuery()->value('domain');
        $this->email = (string) Auth::user()->email;
        $this->admin = preg_replace('/[^A-Za-z0-9._@-]/', '', (string) Auth::user()->username) ?: 'admin';
    }

    private function installs()
    {
        $q = WordPressInstall::with('domain')->latest('id');
        if (! Auth::user()->isAdmin()) {
            $q->where('owner_id', Auth::id());
        }

        return $q->take(20)->get();
    }

    public function with(): array
    {
        $installs = $this->installs();

        return ['sites' => $this->sitesQuery()->pluck('domain'), 'installs' => $installs, 'busy' => $installs->contains(fn ($i) => $i->busy())];
    }

    public function install(): void
    {
        $this->validate([
            'site' => ['required', 'string'],
            'title' => ['required', 'string', 'max:100', 'not_regex:/[\x00-\x1f\x7f]/'],
            'admin' => ['required', 'string', 'max:60', 'regex:/^[A-Za-z0-9._@-]+$/'],
            'email' => ['required', 'email', 'max:255'],
        ], ['admin.regex' => __('Letters, digits, . _ @ and - only.')]);
        $domain = $this->sitesQuery()->where('domain', $this->site)->first();
        abort_unless($domain, 403);
        if (WordPressInstall::where('domain_id', $domain->id)->whereIn('status', ['pending', 'running'])->exists()) {
            $this->addError('site', __('WordPress is already being installed there.'));

            return;
        }
        if ($domain->deploy()->exists()) {
            $this->addError('site', __('The site is published from Git: its files come from the repository.'));

            return;
        }
        // a database is needed: say so now rather than after the wait
        if ($why = app(PlanLimits::class)->refusal($domain->owner, 'databases')) {
            $this->addError('site', $why);

            return;
        }
        $install = WordPressInstall::create(['domain_id' => $domain->id, 'owner_id' => $domain->owner_id, 'requested_by' => Auth::id(),
            'title' => trim($this->title), 'admin' => $this->admin, 'email' => $this->email]);
        AuditLogger::record('wordpress.install_requested', $domain->owner, ['domain' => $domain->domain, 'admin' => $this->admin]);
        InstallWordPress::dispatch($install->id);
        $this->reset('title');
        Flux::toast(text: __('Installing WordPress on :d…', ['d' => $domain->domain]));
    }

    /** The admin password, once: then it is gone from the panel. */
    public function reveal(int $id): void
    {
        $install = WordPressInstall::findOrFail($id);
        abort_unless(Auth::user()->isAdmin() || $install->owner_id === Auth::id(), 403);
        abort_unless($install->status === 'done' && $install->password !== null, 404);
        $this->revealed = ['url' => $install->url, 'admin' => $install->admin, 'password' => $install->password];
        $install->forceFill(['password' => null])->save();
        AuditLogger::record('wordpress.password_shown', $install->owner, ['domain' => $install->domain?->domain]);
        Flux::modal('wp-password')->show();
    }

    public function forgetPassword(): void
    {
        $this->revealed = null;
        Flux::modal('wp-password')->close();
    }
};
?>

<div class="flex h-full w-full flex-1 flex-col gap-6" @if ($busy) wire:poll.3s @endif>
    <div>
        <flux:heading size="xl">{{ __('WordPress') }}</flux:heading>
        <flux:text>{{ __('Install WordPress into a site with a fresh database. The site\'s web folder must be empty (a new site\'s welcome page is fine).') }}</flux:text>
    </div>

    @if ($sites->isEmpty())
        <flux:callout icon="information-circle">{{ __('WordPress needs a site that runs PHP. Ask your administrator for one.') }}</flux:callout>
    @else
        <form wire:submit="install" class="grid max-w-3xl gap-4 rounded-lg border border-zinc-200 p-4 sm:grid-cols-2 dark:border-zinc-700">
            <flux:select wire:model="site" :label="__('Site')">
                @foreach ($sites as $s)
                    <flux:select.option value="{{ $s }}">{{ $s }}</flux:select.option>
                @endforeach
            </flux:select>
            <flux:input wire:model="title" :label="__('Site title')" required maxlength="100" />
            <flux:input wire:model="admin" :label="__('Admin user name')" required maxlength="60" />
            <flux:input wire:model="email" type="email" :label="__('Admin e-mail')" required />
            <div class="flex items-center justify-between gap-3 sm:col-span-2">
                <flux:text size="sm">{{ __('A strong admin password is generated; you can see it once when the install is done.') }}</flux:text>
                <flux:button type="submit" variant="primary" icon="arrow-down-tray">{{ __('Install WordPress') }}</flux:button>
            </div>
        </form>
    @endif

    @if ($installs->isNotEmpty())
        <flux:table>
            <flux:table.columns>
                <flux:table.column>{{ __('Site') }}</flux:table.column>
                <flux:table.column>{{ __('Status') }}</flux:table.column>
                <flux:table.column>{{ __('Database') }}</flux:table.column>
                <flux:table.column>{{ __('Started') }}</flux:table.column>
                <flux:table.column></flux:table.column>
            </flux:table.columns>
            <flux:table.rows>
                @foreach ($installs as $i)
                    <flux:table.row :key="$i->id">
                        <flux:table.cell>
                            <div class="font-medium">{{ $i->domain?->domain }}</div>
                            <flux:text size="sm">{{ $i->title }}</flux:text>
                        </flux:table.cell>
                        <flux:table.cell>
                            @switch($i->status)
                                @case('done')
                                    <flux:badge size="sm" color="green" icon="check-circle">{{ __('Installed :v', ['v' => $i->version]) }}</flux:badge>
                                    @break
                                @case('failed')
                                    <flux:badge size="sm" color="red" icon="x-circle">{{ __('Failed') }}</flux:badge>
                                    <flux:text size="sm" class="mt-1 max-w-md break-words">{{ $i->error }}</flux:text>
                                    @break
                                @default
                                    <flux:badge size="sm" color="zinc" icon="arrow-path">{{ $i->status === 'running' ? __('Installing…') : __('Waiting…') }}</flux:badge>
                            @endswitch
                        </flux:table.cell>
                        <flux:table.cell class="font-mono text-xs">{{ $i->database ?? '–' }}</flux:table.cell>
                        <flux:table.cell>{{ $i->created_at?->diffForHumans() }}</flux:table.cell>
                        <flux:table.cell align="end">
                            @if ($i->status === 'done')
                                <div class="flex justify-end gap-2">
                                    @if ($i->password !== null)
                                        <flux:button size="sm" variant="primary" icon="key" wire:click="reveal({{ $i->id }})">{{ __('Show admin password') }}</flux:button>
                                    @endif
                                    <flux:button size="sm" icon="arrow-top-right-on-square" :href="$i->url.'/wp-admin/'" target="_blank">{{ __('Dashboard') }}</flux:button>
                                </div>
                            @endif
                        </flux:table.cell>
                    </flux:table.row>
                @endforeach
            </flux:table.rows>
        </flux:table>
    @endif

    <flux:modal name="wp-password" class="max-w-lg" :dismissible="false" :closable="false">
        @if ($revealed)
            <div class="space-y-4" data-test="wp-password">
                <flux:heading size="lg">{{ __('WordPress admin for :u', ['u' => $revealed['url']]) }}</flux:heading>
                <flux:callout variant="warning" icon="key">{{ __('Copy it now. The panel has forgotten it; WordPress can send a reset link to the admin e-mail later.') }}</flux:callout>
                <flux:input :value="$revealed['admin']" readonly copyable :label="__('User name')" />
                <flux:input :value="$revealed['password']" readonly copyable class="font-mono" :label="__('Password')" />
                <div class="flex justify-end"><flux:button variant="primary" wire:click="forgetPassword">{{ __('I have saved it') }}</flux:button></div>
            </div>
        @endif
    </flux:modal>
</div>
