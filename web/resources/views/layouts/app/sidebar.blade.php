<!DOCTYPE html>
<html lang="{{ str_replace('_', '-', app()->getLocale()) }}" class="dark">
    <head>
        @include('partials.head')
    </head>
    <body class="app-canvas min-h-screen bg-zinc-50 antialiased dark:bg-zinc-950">
        <flux:sidebar sticky collapsible="mobile" class="border-e border-zinc-200/80 bg-white/80 backdrop-blur dark:border-zinc-800 dark:bg-zinc-900/80">
            <flux:sidebar.header>
                <x-app-logo :sidebar="true" href="{{ route('dashboard') }}" wire:navigate />
                <flux:sidebar.collapse class="lg:hidden" />
            </flux:sidebar.header>

            <flux:sidebar.nav>
                <flux:sidebar.item icon="home" :href="route('dashboard')" :current="request()->routeIs('dashboard')" wire:navigate>
                    {{ __('Dashboard') }}
                </flux:sidebar.item>

                <flux:sidebar.group :heading="__('Websites')" class="grid">
                    <flux:sidebar.item icon="globe-alt" :href="route('sites')" :current="request()->routeIs('sites')" wire:navigate>
                        {{ __('My sites') }}
                    </flux:sidebar.item>
                    <flux:sidebar.item icon="folder-open" :href="route('files')" :current="request()->routeIs('files')" wire:navigate>
                        {{ __('Files') }}
                    </flux:sidebar.item>
                    <flux:sidebar.item icon="cpu-chip" :href="route('apps')" :current="request()->routeIs('apps')" wire:navigate>
                        {{ __('Apps') }}
                    </flux:sidebar.item>
                    <flux:sidebar.item icon="rocket-launch" :href="route('deploy')" :current="request()->routeIs('deploy')" wire:navigate>
                        {{ __('Git deploy') }}
                    </flux:sidebar.item>
                    <flux:sidebar.item icon="document-duplicate" :href="route('staging')" :current="request()->routeIs('staging')" wire:navigate>
                        {{ __('Staging') }}
                    </flux:sidebar.item>
                    <flux:sidebar.item icon="sparkles" :href="route('wordpress')" :current="request()->routeIs('wordpress')" wire:navigate>
                        {{ __('WordPress') }}
                    </flux:sidebar.item>
                    <flux:sidebar.item icon="arrows-right-left" :href="route('site-rules')" :current="request()->routeIs('site-rules')" wire:navigate>
                        {{ __('Redirects & access') }}
                    </flux:sidebar.item>
                    <flux:sidebar.item icon="chart-bar" :href="route('site-logs')" :current="request()->routeIs('site-logs')" wire:navigate>
                        {{ __('Logs & statistics') }}
                    </flux:sidebar.item>
                </flux:sidebar.group>

                <flux:sidebar.group :heading="__('Services')" class="grid">
                    <flux:sidebar.item icon="envelope" :href="route('mail')" :current="request()->routeIs('mail')" wire:navigate>
                        {{ __('Mail') }}
                    </flux:sidebar.item>
                    <flux:sidebar.item icon="globe-europe-africa" :href="route('dns')" :current="request()->routeIs('dns')" wire:navigate>
                        {{ __('DNS') }}
                    </flux:sidebar.item>
                    <flux:sidebar.item icon="archive-box" :href="route('backups')" :current="request()->routeIs('backups')" wire:navigate>
                        {{ __('Backups') }}
                    </flux:sidebar.item>
                    <flux:sidebar.item icon="clock" :href="route('cron')" :current="request()->routeIs('cron')" wire:navigate>
                        {{ __('Cron jobs') }}
                    </flux:sidebar.item>
                </flux:sidebar.group>

                @if (auth()->user()->isAdmin())
                    <flux:sidebar.group :heading="__('Hosting')" class="grid">
                        <flux:sidebar.item icon="server-stack" :href="route('admin.domains')" :current="request()->routeIs('admin.domains')" wire:navigate>
                            {{ __('Domains') }}
                        </flux:sidebar.item>
                        <flux:sidebar.item icon="circle-stack" :href="route('admin.databases')" :current="request()->routeIs('admin.databases')" wire:navigate>
                            {{ __('Databases') }}
                        </flux:sidebar.item>
                        <flux:sidebar.item icon="users" :href="route('admin.users')" :current="request()->routeIs('admin.users')" wire:navigate>
                            {{ __('Users') }}
                        </flux:sidebar.item>
                        <flux:sidebar.item icon="rectangle-stack" :href="route('admin.plans')" :current="request()->routeIs('admin.plans')" wire:navigate>
                            {{ __('Hosting plans') }}
                        </flux:sidebar.item>
                        <flux:sidebar.item icon="scale" :href="route('admin.limits')" :current="request()->routeIs('admin.limits')" wire:navigate>
                            {{ __('Resource limits') }}
                        </flux:sidebar.item>
                        <flux:sidebar.item icon="folder-arrow-down" :href="route('admin.sftp')" :current="request()->routeIs('admin.sftp')" wire:navigate>
                            {{ __('SFTP access') }}
                        </flux:sidebar.item>
                        <flux:sidebar.item icon="arrow-down-on-square-stack" :href="route('admin.import')" :current="request()->routeIs('admin.import')" wire:navigate>
                            {{ __('Import from Virtualmin') }}
                        </flux:sidebar.item>
                    </flux:sidebar.group>

                    <flux:sidebar.group :heading="__('Server')" class="grid">
                        @php($openAlerts = \App\Models\Alert::open()->count())
                        <flux:sidebar.item icon="bell-alert" :href="route('admin.alerts')" :current="request()->routeIs('admin.alerts')" :badge="$openAlerts ?: null" :badge:color="\App\Models\Alert::open()->where('severity', 'critical')->exists() ? 'red' : 'amber'" wire:navigate>
                            {{ __('Alerts') }}
                        </flux:sidebar.item>
                        <flux:sidebar.item icon="chart-bar" :href="route('admin.monitoring')" :current="request()->routeIs('admin.monitoring')" wire:navigate>
                            {{ __('Monitoring') }}
                        </flux:sidebar.item>
                        <flux:sidebar.item icon="document-text" :href="route('admin.logs')" :current="request()->routeIs('admin.logs')" wire:navigate>
                            {{ __('Logs') }}
                        </flux:sidebar.item>
                        <flux:sidebar.item icon="shield-exclamation" :href="route('admin.firewall')" :current="request()->routeIs('admin.firewall')" wire:navigate>
                            {{ __('Firewall') }}
                        </flux:sidebar.item>
                        <flux:sidebar.item icon="shield-check" :href="route('admin.audit')" :current="request()->routeIs('admin.audit')" wire:navigate>
                            {{ __('Audit log') }}
                        </flux:sidebar.item>
                        <flux:sidebar.item icon="at-symbol" :href="route('admin.mail-dns')" :current="request()->routeIs('admin.mail-dns')" wire:navigate>
                            {{ __('Mail & DNS settings') }}
                        </flux:sidebar.item>
                        <flux:sidebar.item icon="archive-box-arrow-down" :href="route('admin.backups')" :current="request()->routeIs('admin.backups')" wire:navigate>
                            {{ __('Backup settings') }}
                        </flux:sidebar.item>
                        <flux:sidebar.item icon="arrow-up-circle" :href="route('admin.updates')" :current="request()->routeIs('admin.updates')" wire:navigate>
                            {{ __('Updates') }}
                        </flux:sidebar.item>
                        <flux:sidebar.item icon="clipboard-document-check" :href="route('admin.setup')" :current="request()->routeIs('admin.setup')" wire:navigate>
                            {{ __('Setup') }}
                        </flux:sidebar.item>
                        <flux:sidebar.item icon="sparkles" :href="route('admin.ai')" :current="request()->routeIs('admin.ai')" wire:navigate>
                            {{ __('AI assistance') }}
                        </flux:sidebar.item>
                    </flux:sidebar.group>
                @endif
            </flux:sidebar.nav>

            <flux:spacer />

            <flux:sidebar.nav>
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
