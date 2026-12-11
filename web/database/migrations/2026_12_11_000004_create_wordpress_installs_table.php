<?php

use Illuminate\Database\Migrations\Migration;
use Illuminate\Database\Schema\Blueprint;
use Illuminate\Support\Facades\Schema;

return new class extends Migration
{
    public function up(): void
    {
        Schema::create('wordpress_installs', function (Blueprint $table) {
            $table->id();
            $table->foreignId('domain_id')->constrained('domains')->cascadeOnDelete();
            $table->foreignId('owner_id')->nullable()->constrained('users')->nullOnDelete();
            $table->foreignId('requested_by')->nullable()->constrained('users')->nullOnDelete();
            $table->string('status', 16)->index(); // pending, running, done, failed
            $table->string('title', 100);
            $table->string('admin', 60);
            $table->string('email');
            $table->string('database')->nullable();
            $table->string('url')->nullable();
            $table->string('version', 20)->nullable();
            // the admin password, encrypted, until its owner has seen it once
            $table->text('password')->nullable();
            $table->text('error')->nullable();
            $table->timestamps();
        });
    }

    public function down(): void
    {
        Schema::dropIfExists('wordpress_installs');
    }
};
