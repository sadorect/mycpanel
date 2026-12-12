<?php

namespace App\Support;

use Illuminate\Support\Str;

/**
 * The user guide shown in the panel (Documentation in the sidebar): one
 * Markdown file per chapter in resources/docs. Chapters marked admin are
 * shown to administrators only.
 */
class Docs
{
    /** slug => [title, admin only] in reading order */
    public const CHAPTERS = [
        'getting-started' => ['Getting started', false],
        'sites' => ['My sites', false],
        'files' => ['Files', false],
        'databases' => ['Databases', false],
        'mail' => ['Mail', false],
        'dns' => ['DNS', false],
        'backups' => ['Backups', false],
        'cron' => ['Cron jobs', false],
        'apps' => ['Apps', false],
        'deploy' => ['Git deploy', false],
        'staging' => ['Staging copies', false],
        'wordpress' => ['WordPress', false],
        'logs' => ['Logs & statistics', false],
        'redirects' => ['Redirects & access', false],
        'account' => ['Your account & security', false],
        'api' => ['API tokens & REST API', false],
        'admin-sites' => ['Sites, users & plans', true],
        'admin-server' => ['Running the server', true],
    ];

    /** @return array<string, string> the chapters this user may read, slug => title */
    public static function chapters(bool $admin): array
    {
        return collect(self::CHAPTERS)->filter(fn ($c) => $admin || ! $c[1])->map(fn ($c) => $c[0])->all();
    }

    public static function html(string $slug): string
    {
        $md = file_get_contents(resource_path("docs/$slug.md"));
        $md = strtr($md, [
            '{panel}' => config('app.name'),
            '{url}' => rtrim(url('/'), '/'),
        ]);

        // the guide is ours, but never let it carry raw HTML or script links
        return Str::markdown($md, ['html_input' => 'escape', 'allow_unsafe_links' => false]);
    }
}
