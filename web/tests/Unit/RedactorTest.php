<?php

namespace Tests\Unit;

use App\Services\Ai\Redactor;
use PHPUnit\Framework\TestCase;

class RedactorTest extends TestCase
{
    public function test_secrets_are_removed_and_errors_kept(): void
    {
        $in = <<<'TXT'
[error] PHP Fatal error:  Uncaught PDOException: SQLSTATE[HY000] [1045] Access denied for user 'shop_wp'@'localhost' (using password: YES) in /home/shop/public_html/wp-includes/class-wpdb.php:1982
define( 'DB_PASSWORD', 'hunter2-secret' );
define('AUTH_KEY', 'x!y@z#long');
DB_PASSWORD=s3cr3t-value
APP_KEY=base64:AbCdEf0123456789AbCdEf0123456789AbCdEf01234=
REDIS_HOST=
mysql://admin:pa55word@db.internal:3306/shop
curl -H "Authorization: Bearer eyJhbGciOiJIUzI1NiJ9.abc.def" https://api.example.com
GET /wp-login.php?user=bob&password=letmein&token=abc123 HTTP/1.1
{"api_key": "AKIA1234567890", "name": "visible"}
'secret' => 'q-1-w-2',
Stripe key sk_live_51H8xYzAbCdEfGhIjKlMnOpQrStUvWx in config
-----BEGIN RSA PRIVATE KEY-----
MIIEpAIBAAKCAQEA1234
-----END RSA PRIVATE KEY-----
/home/shop/public_html/wp-content/plugins/woocommerce-abandoned-cart-recovery-pro/includes/class.php on line 42
commit 1a2b3c4d5e6f7a8b9c0d1e2f3a4b5c6d7e8f9a0b
TXT;
        [$out, $n] = (new Redactor)->redact($in);
        foreach (['hunter2', 'x!y@z', 's3cr3t', 'AbCdEf0123', 'pa55word', 'eyJhbGci', 'letmein', 'abc123', 'AKIA1234567890', 'q-1-w-2', 'sk_live_51H8', 'MIIEpAIB'] as $secret) {
            $this->assertStringNotContainsString($secret, $out, $secret);
        }
        foreach (["Access denied for user 'shop_wp'@'localhost' (using password: YES)", '/home/shop/public_html/wp-includes/class-wpdb.php:1982', 'DB_PASSWORD=[removed]',
            '"name": "visible"', 'mysql://[removed]@db.internal:3306/shop', 'woocommerce-abandoned-cart-recovery-pro/includes/class.php on line 42', 'REDIS_HOST=', 'user=bob'] as $kept) {
            $this->assertStringContainsString($kept, $out, $kept);
        }
        $this->assertGreaterThanOrEqual(12, $n);
    }

    public function test_plain_errors_are_unchanged(): void
    {
        $in = "[Fri Dec 12 03:00:01.123456 2026] [proxy_fcgi:error] [pid 1234] [client 203.0.113.5:51234] AH01071: Got error 'Primary script unknown'";
        $this->assertSame([$in, 0], (new Redactor)->redact($in));
    }
}
