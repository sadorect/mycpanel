<?php

use App\Models\Domain;
use Illuminate\Support\Facades\Auth;
use Livewire\Attributes\Title;
use Livewire\Component;

new #[Title('My sites')] class extends Component {
    public function with(): array
    {
        return ['sites' => Domain::where('owner_id', Auth::id())->orderBy('domain')->get()];
    }
};
?>

<div class="flex h-full w-full flex-1 flex-col gap-4">
    <flux:heading size="xl">{{ __('My sites') }}</flux:heading>
    @forelse ($sites as $site)
        <div class="rounded-xl border border-neutral-200 p-4 dark:border-neutral-700" data-test="site">
            <div class="flex items-center justify-between">
                <div class="font-medium">{{ $site->domain }}</div>
                <flux:badge size="sm" :color="$site->status->color()">{{ $site->status->value }}</flux:badge>
            </div>
            <flux:text size="sm" class="mt-1">{{ __('Files: :path', ['path' => $site->docRoot()]) }}</flux:text>
            <flux:text size="sm">{{ $site->php_version ? __('PHP :v (runs as :user)', ['v' => $site->php_version, 'user' => $site->system_user]) : __('Static site (no PHP)') }}</flux:text>
        </div>
    @empty
        <flux:text>{{ __('You have no sites yet. An administrator can create one for you.') }}</flux:text>
    @endforelse
</div>
