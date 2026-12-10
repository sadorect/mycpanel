<?php

use Illuminate\Database\Migrations\Migration;
use Illuminate\Database\Schema\Blueprint;
use Illuminate\Support\Facades\Schema;

return new class extends Migration
{
    public function up(): void
    {
        Schema::table('domains', function (Blueprint $table) {
            $table->boolean('https')->default(false)->after('web_dir');
            $table->boolean('hsts')->default(false)->after('https');
            // refreshed from the agent by mycpanel:sync-certificates
            $table->timestamp('cert_expires_at')->nullable()->after('hsts');
            $table->text('cert_error')->nullable()->after('cert_expires_at');
        });
    }

    public function down(): void
    {
        Schema::table('domains', function (Blueprint $table) {
            $table->dropColumn(['https', 'hsts', 'cert_expires_at', 'cert_error']);
        });
    }
};
