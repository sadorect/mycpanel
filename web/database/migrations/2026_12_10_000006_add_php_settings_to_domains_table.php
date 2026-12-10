<?php

use Illuminate\Database\Migrations\Migration;
use Illuminate\Database\Schema\Blueprint;
use Illuminate\Support\Facades\Schema;

return new class extends Migration
{
    public function up(): void
    {
        Schema::table('domains', function (Blueprint $table) {
            // memory_mb, upload_mb, max_execution_sec, max_children (0 / missing = default)
            $table->json('php_settings')->nullable()->after('web_dir');
        });
    }

    public function down(): void
    {
        Schema::table('domains', function (Blueprint $table) {
            $table->dropColumn('php_settings');
        });
    }
};
