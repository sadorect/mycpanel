<!DOCTYPE html>
<html lang="{{ str_replace('_', '-', app()->getLocale()) }}" class="dark">
    <head>
        @include('partials.head')
    </head>
    <body class="app-canvas min-h-screen bg-zinc-50 antialiased dark:bg-zinc-950">
        <div class="grid min-h-dvh lg:grid-cols-[minmax(0,1.1fr)_minmax(0,1fr)]">
            {{-- the brand side: what this panel is, on large screens --}}
            <div class="brand-gradient relative hidden overflow-hidden p-8 text-white lg:flex lg:flex-col xl:p-12">
                {{-- soft shapes over the gradient --}}
                <div class="pointer-events-none absolute -top-32 -right-24 size-[28rem] rounded-full bg-white/10 blur-3xl"></div>
                <div class="pointer-events-none absolute -bottom-40 -left-24 size-[32rem] rounded-full bg-indigo-950/30 blur-3xl"></div>
                <svg class="pointer-events-none absolute inset-0 h-full w-full opacity-[0.07]" aria-hidden="true">
                    <defs>
                        <pattern id="auth-grid" width="32" height="32" patternUnits="userSpaceOnUse">
                            <path d="M32 0H0V32" fill="none" stroke="white" stroke-width="1" />
                        </pattern>
                    </defs>
                    <rect width="100%" height="100%" fill="url(#auth-grid)" />
                </svg>

                <a href="{{ route('home') }}" class="relative flex items-center gap-3 text-lg font-semibold" wire:navigate>
                    <span class="flex size-10 items-center justify-center rounded-xl bg-white/15 ring-1 ring-white/25 backdrop-blur">
                        <x-app-logo-icon class="size-6 fill-current text-white" />
                    </span>
                    {{ config('app.name', 'mycpanel') }}
                </a>

                <div class="relative my-auto max-w-lg py-8">
                    <h1 class="text-4xl leading-tight font-semibold tracking-tight [@media(min-height:56rem)]:xl:text-5xl">{{ __('Your server, under control.') }}</h1>
                    <p class="mt-3 text-lg text-white/80">{{ __('Sites, mail, DNS, databases and backups on your own server, managed from one place.') }}</p>

                    <ul class="mt-8 grid gap-3 sm:grid-cols-2">
                        @foreach ([
                            ['globe-alt', __('Sites with HTTPS'), __('PHP per site, Let\'s Encrypt built in')],
                            ['rocket-launch', __('Git deploys'), __('Push to deploy, with staging copies')],
                            ['archive-box', __('Tested backups'), __('Restored every week to prove they work')],
                            ['bell-alert', __('Alerts that reach you'), __('By mail, webhook or Telegram')],
                        ] as [$icon, $title, $text])
                            <li class="flex gap-3 rounded-2xl bg-white/10 p-3.5 ring-1 ring-white/15 backdrop-blur-sm">
                                <flux:icon :icon="$icon" class="size-6 shrink-0 text-white" />
                                <div>
                                    <div class="font-medium">{{ $title }}</div>
                                    <div class="text-sm text-white/75">{{ $text }}</div>
                                </div>
                            </li>
                        @endforeach
                    </ul>
                </div>

                <p class="relative text-sm text-white/70">{{ __('Every change to the server goes through a small agent with a fixed set of checked operations, and is recorded in the audit log.') }}</p>
            </div>

            {{-- the form --}}
            <div class="flex items-center justify-center px-5 py-4 sm:px-8">
                <div class="rise w-full max-w-sm">
                    <a href="{{ route('home') }}" class="mb-6 flex flex-col items-center gap-3 font-semibold lg:hidden" wire:navigate>
                        <span class="brand-gradient flex size-12 items-center justify-center rounded-2xl shadow-lg shadow-indigo-500/30">
                            <x-app-logo-icon class="size-7 fill-current text-white" />
                        </span>
                        <span class="text-lg text-zinc-900 dark:text-white">{{ config('app.name', 'mycpanel') }}</span>
                    </a>
                    <div class="flex flex-col gap-5 rounded-3xl border border-zinc-200 bg-white/90 p-6 shadow-xl shadow-zinc-900/5 backdrop-blur sm:p-6 dark:border-zinc-800 dark:bg-zinc-900/80 dark:shadow-black/30">
                        {{ $slot }}
                    </div>
                </div>
            </div>
        </div>

        @persist('toast')
            <flux:toast.group>
                <flux:toast />
            </flux:toast.group>
        @endpersist

        @fluxScripts
    </body>
</html>
