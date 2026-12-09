<x-layouts::auth :title="__('Register')">
    <div class="flex flex-col gap-6">
        <x-auth-header :title="__('Create an account')" :description="__('Enter your details below to create your account')" />

        <!-- Session Status -->
        <x-auth-session-status class="text-center" :status="session('status')" />

        <form method="POST" action="{{ route('register.store') }}" class="flex flex-col gap-6">
            @csrf
            <!-- Name -->
            <flux:input
                name="name"
                :label="__('Name')"
                :value="old('name')"
                type="text"
                required
                autofocus
                autocomplete="name"
                :placeholder="__('Full name')"
            />

            <!-- Username (live availability check) -->
            <div
                x-data="{ msg: '', ok: null, timer: null,
                    check(v) {
                        clearTimeout(this.timer);
                        if (v.length < 3) { this.msg = ''; this.ok = null; return; }
                        this.timer = setTimeout(async () => {
                            const r = await fetch('{{ route('username.available') }}?username=' + encodeURIComponent(v), { headers: { Accept: 'application/json', 'X-Requested-With': 'XMLHttpRequest' } });
                            if (!r.ok) { this.msg = ''; this.ok = null; return; }
                            const d = await r.json();
                            this.ok = d.available;
                            this.msg = d.available ? '{{ __('Username is available.') }}' : (d.message || '');
                        }, 400);
                    } }"
                @input="if ($event.target.name === 'username') check($event.target.value)"
            >
                <flux:input
                    name="username"
                    :label="__('Username')"
                    :value="old('username')"
                    type="text"
                    required
                    autocomplete="username"
                    :placeholder="__('letters, numbers, . _ -')"
                />
                <p x-show="msg" x-text="msg" :class="ok ? 'text-green-600' : 'text-red-600'" class="mt-1 text-sm" aria-live="polite"></p>
            </div>

            <!-- Email Address -->
            <flux:input
                name="email"
                :label="__('Email address')"
                :value="old('email')"
                type="email"
                required
                autocomplete="email"
                placeholder="email@example.com"
            />

            <!-- Password -->
            <flux:input
                name="password"
                :label="__('Password')"
                type="password"
                required
                autocomplete="new-password"
                :placeholder="__('Password')"
                passwordrules="{{ \Illuminate\Validation\Rules\Password::defaults()->toPasswordRulesString() }}"
                viewable
            />

            <!-- Password strength (advisory; the server enforces the real policy) -->
            <div
                x-data="{ s: 0, label: '',
                    score(p) {
                        let n = 0;
                        if (p.length >= 8) n++;
                        if (p.length >= 12) n++;
                        if (/[a-z]/.test(p) && /[A-Z]/.test(p)) n++;
                        if (/\d/.test(p)) n++;
                        if (/[^A-Za-z0-9]/.test(p)) n++;
                        this.s = p.length ? Math.max(1, n) : 0;
                        this.label = ['', 'Very weak', 'Weak', 'Fair', 'Good', 'Strong'][this.s];
                    } }"
                @input.window="if ($event.target.name === 'password') score($event.target.value)"
                x-show="s > 0" x-cloak
                class="-mt-3"
            >
                <div class="h-1.5 w-full rounded bg-zinc-200 dark:bg-zinc-700">
                    <div class="h-1.5 rounded transition-all"
                         :class="s <= 2 ? 'bg-red-500' : (s <= 3 ? 'bg-yellow-500' : 'bg-green-500')"
                         :style="`width: ${s * 20}%`"></div>
                </div>
                <p class="mt-1 text-xs text-zinc-600 dark:text-zinc-400" x-text="'Password strength: ' + label" aria-live="polite"></p>
            </div>

            <!-- Confirm Password -->
            <flux:input
                name="password_confirmation"
                :label="__('Confirm password')"
                type="password"
                required
                autocomplete="new-password"
                :placeholder="__('Confirm password')"
                passwordrules="{{ \Illuminate\Validation\Rules\Password::defaults()->toPasswordRulesString() }}"
                viewable
            />

            <x-captcha />

            <div class="flex items-center justify-end">
                <flux:button type="submit" variant="primary" class="w-full" data-test="register-user-button">
                    {{ __('Create account') }}
                </flux:button>
            </div>
        </form>

        <div class="space-x-1 rtl:space-x-reverse text-center text-sm text-zinc-600 dark:text-zinc-400">
            <span>{{ __('Already have an account?') }}</span>
            <flux:link :href="route('login')" wire:navigate>{{ __('Log in') }}</flux:link>
        </div>
    </div>
</x-layouts::auth>
