<?php

namespace Tests\Unit;

use App\Support\UploadLimit;
use Tests\TestCase;

class UploadLimitTest extends TestCase
{
    public function test_ini_sizes_and_the_effective_limit(): void
    {
        $this->assertSame(2 * 1024 * 1024, UploadLimit::iniBytes('2M'));
        $this->assertSame(1024 ** 3, UploadLimit::iniBytes('1g'));
        $this->assertSame(512, UploadLimit::iniBytes('512'));
        $this->assertSame(PHP_INT_MAX, UploadLimit::iniBytes('0'));

        // never above PHP's own limits, which drop bigger files silently
        $php = min(UploadLimit::iniBytes(ini_get('upload_max_filesize')), UploadLimit::request());
        $this->assertSame(min(UploadLimit::configured(), $php), UploadLimit::file());
        $this->assertSame(UploadLimit::file() < UploadLimit::configured(), UploadLimit::phpLimitsTooLow());
        $this->assertGreaterThanOrEqual(1, UploadLimit::fileKb());
        $this->assertStringContainsString('upload_max_filesize', UploadLimit::phpNote());
    }
}
