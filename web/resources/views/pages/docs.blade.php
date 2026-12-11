<?php

use App\Support\Docs;
use Illuminate\Support\Facades\Auth;
use Livewire\Attributes\Title;
use Livewire\Component;

/** The user guide. */
new #[Title('Documentation')] class extends Component {
    public string $page = 'getting-started';

    public function mount(string $page = 'getting-started'): void
    {
        abort_unless(array_key_exists($page, Docs::chapters(Auth::user()->isAdmin())), 404);
        $this->page = $page;
    }

    public function with(): array
    {
        $chapters = Docs::chapters(Auth::user()->isAdmin());
        $slugs = array_keys($chapters);
        $i = array_search($this->page, $slugs, true);

        return [
            'chapters' => $chapters,
            'html' => Docs::html($this->page),
            'prev' => $slugs[$i - 1] ?? null,
            'next' => $slugs[$i + 1] ?? null,
        ];
    }
};
?>

<div class="flex w-full flex-col gap-6 lg:flex-row lg:items-start">
    <nav class="lg:sticky lg:top-6 lg:w-60 lg:shrink-0" aria-label="{{ __('Documentation') }}">
        <flux:heading class="mb-2">{{ __('Documentation') }}</flux:heading>
        <flux:navlist>
            @foreach ($chapters as $slug => $title)
                @if ($slug === 'admin-sites')
                    <flux:navlist.group :heading="__('Administration')" class="mt-3" />
                @endif
                <flux:navlist.item :href="route('docs', $slug)" :current="$slug === $page" wire:navigate>{{ __($title) }}</flux:navlist.item>
            @endforeach
        </flux:navlist>
    </nav>

    <div class="min-w-0 max-w-3xl flex-1">
        <article class="docs" data-test="docs">{!! $html !!}</article>

        <div class="mt-10 flex justify-between gap-3 border-t border-zinc-200 pt-4 dark:border-zinc-700">
            @if ($prev)
                <flux:button variant="ghost" icon="arrow-left" :href="route('docs', $prev)" wire:navigate>{{ __($chapters[$prev]) }}</flux:button>
            @else
                <span></span>
            @endif
            @if ($next)
                <flux:button variant="ghost" icon-trailing="arrow-right" :href="route('docs', $next)" wire:navigate>{{ __($chapters[$next]) }}</flux:button>
            @endif
        </div>
    </div>
</div>
