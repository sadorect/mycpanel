@props([
    'title',
    'description',
])

<div class="flex w-full flex-col text-center">
    <flux:heading size="xl" level="1">{{ $title }}</flux:heading>
    <flux:subheading class="[@media(max-height:40rem)]:hidden">{{ $description }}</flux:subheading>
</div>
