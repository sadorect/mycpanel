<?php

namespace Tests\Feature;

use Tests\TestCase;

/**
 * In the browser, wire:submit="x" / wire:click="x" call $wire.x — and some
 * names are Livewire's own helpers there (wire:submit="upload" ran the
 * file-upload helper, threw, and never reached the server). Server-side
 * tests call the method directly and cannot notice, hence this check.
 */
class LivewireActionNamesTest extends TestCase
{
    private const RESERVED = ['upload', 'uploadMultiple', 'removeUpload', 'cancelUpload', 'get', 'set', 'call', 'on', 'watch', 'entangle', 'dispatch', 'js'];

    public function test_no_view_binds_an_action_to_a_livewire_helper_name(): void
    {
        $pattern = '/wire:(?:submit|click|change|keydown[\w.-]*|blur)(?:\.[\w-]+)*="('.implode('|', self::RESERVED).')\b/';
        $found = [];
        $files = new \RecursiveIteratorIterator(new \RecursiveDirectoryIterator(resource_path('views')));
        foreach ($files as $f) {
            if (str_ends_with($f->getFilename(), '.blade.php') && preg_match_all($pattern, file_get_contents($f->getPathname()), $m)) {
                $found[] = $f->getFilename().': '.implode(', ', $m[1]);
            }
        }
        $this->assertSame([], $found, 'actions named like $wire helpers never reach the server');
    }
}
