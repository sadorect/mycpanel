@php
    $admin = auth()->user()->isAdmin();
    $sections = [
        'websites' => ['heading' => __('Websites'), 'items' => [
            'sites' => ['globe-alt', __('My sites')],
            'files' => ['folder-open', __('Files')],
            'apps' => ['cpu-chip', __('Apps')],
            'deploy' => ['rocket-launch', __('Git deploy')],
            'staging' => ['document-duplicate', __('Staging')],
            'wordpress' => ['sparkles', __('WordPress')],
            'site-rules' => ['arrows-right-left', __('Redirects & access')],
            'site-logs' => ['chart-bar', __('Logs & statistics')],
        ]],
        'services' => ['heading' => __('Services'), 'items' => [
            'mail' => ['envelope', __('Mail')],
            'dns' => ['globe-europe-africa', __('DNS')],
            'backups' => ['archive-box', __('Backups')],
            'cron' => ['clock', __('Cron jobs')],
        ]],
    ];
    $alerts = null;
    if ($admin) {
        $sections['hosting'] = ['heading' => __('Hosting'), 'items' => [
            'admin.domains' => ['server-stack', __('Domains')],
            'admin.databases' => ['circle-stack', __('Databases')],
            'admin.users' => ['users', __('Users')],
            'admin.plans' => ['rectangle-stack', __('Hosting plans')],
            'admin.limits' => ['scale', __('Resource limits')],
            'admin.sftp' => ['folder-arrow-down', __('SFTP access')],
            'admin.import' => ['arrow-down-on-square-stack', __('Import from Virtualmin')],
        ]];
        $sections['server'] = ['heading' => __('Server'), 'items' => [
            'admin.alerts' => ['bell-alert', __('Alerts')],
            'admin.monitoring' => ['chart-bar', __('Monitoring')],
            'admin.logs' => ['document-text', __('Logs')],
            'admin.firewall' => ['shield-exclamation', __('Firewall')],
            'admin.audit' => ['shield-check', __('Audit log')],
            'admin.mail-dns' => ['at-symbol', __('Mail & DNS settings')],
            'admin.backups' => ['archive-box-arrow-down', __('Backup settings')],
            'admin.updates' => ['arrow-up-circle', __('Updates')],
            'admin.setup' => ['clipboard-document-check', __('Setup')],
            'admin.ai' => ['sparkles', __('AI assistance')],
        ]];
        $alerts = ['open' => \App\Models\Alert::open()->count(), 'critical' => \App\Models\Alert::open()->where('severity', 'critical')->exists()];
    }
    // the section in use; on pages outside all of them, the first
    $routeName = request()->route()?->getName();
    $openSection = collect($sections)->search(fn ($s) => isset($s['items'][$routeName])) ?: 'websites';
@endphp
<!DOCTYPE html>
<html lang="{{ str_replace('_', '-', app()->getLocale()) }}" class="dark">
    <head>
        @include('partials.head')
    </head>
    <body class="app-canvas min-h-screen bg-zinc-50 antialiased dark:bg-zinc-950">
        <flux:sidebar sticky collapsible="mobile" class="border-e border-zinc-200/80 bg-white/80 backdrop-blur lg:h-dvh dark:border-zinc-800 dark:bg-zinc-900/80 [&>[x-persist]]:flex [&>[x-persist]]:min-h-0 [&>[x-persist]]:flex-1 [&>[x-persist]]:flex-col">
            <flux:sidebar.header>
                <x-app-logo :sidebar="true" href="{{ route('dashboard') }}" wire:navigate />
                <flux:sidebar.collapse class="lg:hidden" />
            </flux:sidebar.header>

            {{-- Kept in place, with its scroll position, while pages change beside it (resources/js/nav.js). --}}
            @persist('nav-'.auth()->id().'-'.($admin ? 'admin' : 'user'))
                <flux:sidebar.nav data-nav wire:navigate:scroll class="-mx-2 min-h-0! flex-1 overflow-y-auto! overscroll-contain px-2" :aria-label="__('Main menu')">
                    <x-nav-item route="dashboard" icon="home" :label="__('Dashboard')" />

                    @foreach ($sections as $key => $section)
                        <x-nav-section :key="$key" :heading="$section['heading']" :open="$key === $openSection" :alerts="$key === 'server' ? $alerts : null">
                            @foreach ($section['items'] as $name => [$icon, $label])
                                <x-nav-item :route="$name" :icon="$icon" :label="$label" :alerts="$name === 'admin.alerts' ? $alerts : null" />
                            @endforeach
                        </x-nav-section>
                    @endforeach
                </flux:sidebar.nav>
            @endpersist

            {{-- What the kept menu cannot know by itself: read after every page change. --}}
            <div id="nav-state" hidden data-current="{{ request()->route()?->getName() }}" data-alerts="{{ $alerts['open'] ?? 0 }}" data-critical="{{ ($alerts['critical'] ?? false) ? 1 : 0 }}"></div>

            <flux:sidebar.nav class="border-t border-zinc-200/80 pt-3 dark:border-zinc-800">
                <flux:sidebar.item icon="book-open-text" :href="route('docs')" :current="request()->routeIs('docs')" wire:navigate>
                    {{ __('Documentation') }}
                </flux:sidebar.item>
            </flux:sidebar.nav>

            <x-desktop-user-menu class="hidden lg:block" :name="auth()->user()->name" />
        </flux:sidebar>

        <!-- Mobile User Menu -->
        <flux:header class="sticky top-0 z-30 border-b border-zinc-200/80 bg-white/80 backdrop-blur lg:hidden dark:border-zinc-800 dark:bg-zinc-900/80">
            <flux:sidebar.toggle class="lg:hidden" icon="bars-2" inset="left" />

            <x-app-logo href="{{ route('dashboard') }}" class="ms-1" wire:navigate />

            <flux:spacer />

            <flux:dropdown position="top" align="end">
                <flux:profile
                    :initials="auth()->user()->initials()"
                    icon-trailing="chevron-down"
                />

                <flux:menu>
                    <flux:menu.radio.group>
                        <div class="p-0 text-sm font-normal">
                            <div class="flex items-center gap-2 px-1 py-1.5 text-start text-sm">
                                <flux:avatar
                                    :name="auth()->user()->name"
                                    :initials="auth()->user()->initials()"
                                />

                                <div class="grid flex-1 text-start text-sm leading-tight">
                                    <flux:heading class="truncate">{{ auth()->user()->name }}</flux:heading>
                                    <flux:text class="truncate">{{ auth()->user()->email }}</flux:text>
                                </div>
                            </div>
                        </div>
                    </flux:menu.radio.group>

                    <flux:menu.separator />

                    <flux:menu.radio.group>
                        <flux:menu.item :href="route('profile.edit')" icon="cog" wire:navigate>
                            {{ __('Settings') }}
                        </flux:menu.item>
                    </flux:menu.radio.group>

                    <flux:menu.separator />

                    <form method="POST" action="{{ route('logout') }}" class="w-full">
                        @csrf
                        <flux:menu.item
                            as="button"
                            type="submit"
                            icon="arrow-right-start-on-rectangle"
                            class="w-full cursor-pointer"
                            data-test="logout-button"
                        >
                            {{ __('Log out') }}
                        </flux:menu.item>
                    </form>
                </flux:menu>
            </flux:dropdown>
        </flux:header>

        {{ $slot }}

        @persist('toast')
            <flux:toast.group>
                <flux:toast />
            </flux:toast.group>
        @endpersist

        @fluxScripts
    </body>
</html>
