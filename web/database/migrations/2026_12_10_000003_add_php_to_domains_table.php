<?php

use Illuminate\Database\Migrations\Migration;
use Illuminate\Database\Schema\Blueprint;
use Illuminate\Support\Facades\Schema;

return new class extends Migration
{
    public function up(): void
    {
        Schema::table('domains', function (Blueprint $table) {
            // null = static site; otherwise an installed PHP-FPM version such as "8.3"
            $table->string('php_version', 8)->nullable()->after('system_user');
            // web root inside public_html, e.g. "public" for Laravel; '' = public_html itself
            $table->string('web_dir', 140)->default('')->after('php_version');
        });
    }

    public function down(): void
    {
        Schema::table('domains', function (Blueprint $table) {
            $table->dropColumn(['php_version', 'web_dir']);
        });
    }
};
