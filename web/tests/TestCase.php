<?php

namespace Tests;

use App\Audit\AuditLogger;
use Illuminate\Foundation\Testing\TestCase as BaseTestCase;
use Laravel\Fortify\Features;

abstract class TestCase extends BaseTestCase
{
    /** Set to true in a test that deliberately breaks audit writes. */
    protected bool $allowAuditFailures = false;

    protected function setUp(): void
    {
        parent::setUp();
        AuditLogger::$failures = 0;
    }

    protected function tearDown(): void
    {
        // The logger fails open in production; here a swallowed write is a bug.
        $failures = AuditLogger::$failures;
        parent::tearDown();

        if (! $this->allowAuditFailures) {
            $this->assertSame(0, $failures, 'An audit log write failed and was swallowed. Check storage/logs/laravel.log.');
        }
    }

    protected function skipUnlessFortifyHas(string $feature, ?string $message = null): void
    {
        if (! Features::enabled($feature)) {
            $this->markTestSkipped($message ?? "Fortify feature [{$feature}] is not enabled.");
        }
    }
}
