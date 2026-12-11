<?php

namespace Tests\Feature;

use App\Models\AuditLog;
use App\Models\HostedDatabase;
use App\Models\User;
use Illuminate\Foundation\Testing\RefreshDatabase;
use Illuminate\Http\Client\Request;
use Illuminate\Support\Facades\Http;
use Livewire\Livewire;
use Tests\TestCase;

/** The database web UI. */
class DatabaseConsoleTest extends TestCase
{
    use RefreshDatabase;

    private function fakeAgent(): void
    {
        Http::fake(['agent/v1/databases/query' => function (Request $r) {
            $sql = $r['sql'];
            $set = fn (array $cols, array $rows, bool $more = false) => Http::response(['results' => [['columns' => $cols, 'rows' => $rows, 'truncated' => $more]], 'duration_ms' => 3]);

            return match (true) {
                str_contains($sql, 'information_schema.TABLES') => $set(['n', 'r', 'b', 't'], [['posts', '120', '16384', 'BASE TABLE'], ['we`ird', '0', '0', 'VIEW']]),
                str_contains($sql, 'information_schema.COLUMNS') => $set(['n', 't', 'nl', 'k', 'd'], [['id', 'int(11)', 'NO', 'PRI', null], ['title', 'varchar(50)', 'YES', '', null]]),
                str_starts_with($sql, 'SELECT * FROM `posts`') => $set(['id', 'title'], array_map(fn ($i) => [(string) $i, $i === 1 ? null : "t$i"], range(1, 51))),
                str_contains($sql, 'syntax') => Http::response(['error' => "You have an error in your SQL syntax near 'syntax'"], 422),
                default => Http::response(['results' => [['columns' => [], 'rows' => [], 'truncated' => false, 'command' => 'UPDATE 2'], ['columns' => ['answer'], 'rows' => [['42']], 'truncated' => false]], 'duration_ms' => 5]),
            };
        }]);
    }

    private function db(User $owner): HostedDatabase
    {
        return HostedDatabase::create(['engine' => 'mysql', 'name' => 'shop_wp', 'owner_id' => $owner->id, 'system_user' => 'shop']);
    }

    public function test_owner_browses_tables_and_runs_sql(): void
    {
        $this->fakeAgent();
        $owner = User::factory()->create();
        $db = $this->db($owner);

        $this->actingAs($owner)->get(route('databases.console', $db))->assertOk()->assertSee('shop_wp')->assertSee('posts')->assertSee('we`ird');

        $page = Livewire::actingAs($owner)->test('pages::database-console', ['database' => $db])
            ->call('open', 'posts')->assertSet('table', 'posts')->assertSee('varchar(50)')->assertSee('NULL')->assertSee('t50')->assertDontSee('t51')
            ->assertSet('browse.more', true)
            ->call('open', 'posts', 2);
        Http::assertSent(fn (Request $r) => $r['sql'] === 'SELECT * FROM `posts` LIMIT 51 OFFSET 50' && $r['name'] === 'shop_wp' && $r['engine'] === 'mysql');
        Http::assertSent(fn (Request $r) => str_contains($r['sql'], "TABLE_NAME = 'posts'"));
        // only tables the database has: no made-up names
        $page->call('open', 'posts; DROP TABLE x')->assertNotFound();

        Livewire::actingAs($owner)->test('pages::database-console', ['database' => $db])
            ->set('sql', 'UPDATE posts SET title = 1; SELECT 42 AS answer')->call('execute')
            ->assertSee('UPDATE 2')->assertSee('answer')->assertSee('42')->assertSet('error', null)
            ->set('sql', 'this is a syntax error')->call('execute')->assertSee('error in your SQL syntax');
        $this->assertSame(2, AuditLog::where('event', 'database.query')->count());
        $this->assertSame('UPDATE posts SET title = 1; SELECT 42 AS answer', AuditLog::where('event', 'database.query')->oldest('id')->first()->metadata['sql']);
    }

    public function test_identifiers_are_quoted_for_the_engine(): void
    {
        $this->fakeAgent();
        $owner = User::factory()->create();
        $db = $this->db($owner);
        Livewire::actingAs($owner)->test('pages::database-console', ['database' => $db])->call('open', 'we`ird');
        Http::assertSent(fn (Request $r) => str_starts_with($r['sql'], 'SELECT * FROM `we``ird`'));
    }

    public function test_others_cannot_open_a_database(): void
    {
        $this->fakeAgent();
        $db = $this->db(User::factory()->create());
        $this->actingAs(User::factory()->create())->get(route('databases.console', $db))->assertForbidden();
        $this->actingAs(User::factory()->admin()->create())->get(route('databases.console', $db))->assertOk();
    }
}
