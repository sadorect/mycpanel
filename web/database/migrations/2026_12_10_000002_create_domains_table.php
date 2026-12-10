<?php

use Illuminate\Database\Migrations\Migration;
use Illuminate\Database\Schema\Blueprint;
use Illuminate\Support\Facades\Schema;

return new class extends Migration
{
    public function up(): void
    {
        Schema::create('domains', function (Blueprint $table) {
            $table->id();
            $table->string('domain', 253)->unique();
            // Panel account that owns the site. Kept (as null) if that account is deleted,
            // so the site stays visible to admins instead of vanishing.
            $table->foreignId('owner_id')->nullable()->constrained('users')->nullOnDelete();
            $table->string('system_user', 16)->index();
            $table->string('status', 16)->default('pending')->index();
            $table->text('last_error')->nullable();
            $table->timestamps();
        });
    }

    public function down(): void
    {
        Schema::dropIfExists('domains');
    }
};
