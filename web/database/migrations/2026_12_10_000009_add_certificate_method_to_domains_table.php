<?php

use Illuminate\Database\Migrations\Migration;
use Illuminate\Database\Schema\Blueprint;
use Illuminate\Support\Facades\Schema;

return new class extends Migration
{
    public function up(): void
    {
        Schema::table('domains', function (Blueprint $table) {
            // http-01 | dns-01 | upload (refreshed from the agent, like the expiry)
            $table->string('cert_method', 16)->nullable()->after('cert_error');
            $table->json('cert_names')->nullable()->after('cert_method');
        });
    }

    public function down(): void
    {
        Schema::table('domains', function (Blueprint $table) {
            $table->dropColumn(['cert_method', 'cert_names']);
        });
    }
};
