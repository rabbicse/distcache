<?php

namespace Tests\Feature;

use App\Events\Ping;
use App\Jobs\RecordVisit;
use Illuminate\Support\Facades\Artisan;
use Illuminate\Support\Facades\Cache;
use Illuminate\Support\Facades\Queue;
use Illuminate\Support\Facades\Redis;
use Predis\Client;
use Tests\TestCase;

/** Each test drives one Laravel Redis integration against the DistCache server in DISTCACHE_ADDR. */
class DistCacheTest extends TestCase
{
    public function test_cache_store(): void
    {
        $calls = 0;
        $value = function () use (&$calls) {
            return Cache::remember('answer', 60, function () use (&$calls) {
                $calls++;

                return 42;
            });
        };

        $this->assertEquals(42, $value());
        $this->assertEquals(42, $value());
        $this->assertSame(1, $calls, 'second read must come from Redis');

        // The key lives in database 1 (the "cache" connection) with a TTL.
        $ttl = $this->rawRedis(1)->ttl('ex:laravel:cache:answer');
        $this->assertGreaterThan(0, $ttl);

        Cache::put('n', 1, 60);
        $this->assertSame(2, Cache::increment('n'));
        $this->assertTrue(Cache::add('once', 'x', 60));
        $this->assertFalse(Cache::add('once', 'y', 60));
        Cache::forget('answer');
        $this->assertNull(Cache::get('answer'));
    }

    public function test_cache_tags_and_locks(): void
    {
        // Tags use SADD/SSCAN style bookkeeping; locks use SET NX PX plus a Lua release script.
        Cache::tags(['people'])->put('ada', 'lovelace', 60);
        $this->assertSame('lovelace', Cache::tags(['people'])->get('ada'));
        Cache::tags(['people'])->flush();
        $this->assertNull(Cache::tags(['people'])->get('ada'));

        $lock = Cache::lock('job', 10);
        $this->assertTrue($lock->get());
        $this->assertFalse(Cache::lock('job', 10)->get());
        $this->assertTrue($lock->release());
        $this->assertTrue(Cache::lock('job', 10)->get());
    }

    public function test_session_driver(): void
    {
        $first = $this->get('/visit');
        $first->assertJson(['count' => 1]);

        // Send the session cookie back and the counter must continue from Redis.
        $name = config('session.cookie');
        $cookie = $first->getCookie($name);
        $this->assertNotNull($cookie);
        $second = $this->withCookie($name, $cookie->getValue())->get('/visit');
        $second->assertJson(['count' => 2]);

        // The session payload is one string key in database 0 (the session store prefix is cache:).
        $keys = $this->rawRedis(0)->keys('ex:laravel:cache:*');
        $this->assertCount(1, $keys);
        $this->assertStringContainsString('count', $this->rawRedis(0)->get($keys[0]));
    }

    public function test_queue_job_runs_through_the_worker(): void
    {
        RecordVisit::dispatch('home');
        $this->assertSame(1, Queue::size('default'));
        $this->assertSame(1, $this->rawRedis(0)->llen('ex:laravel:queues:default'));

        // One pass of the worker: reserves the job (Lua), runs it, deletes it (Lua).
        $this->assertSame(0, Artisan::call('queue:work', ['--once' => true, '--queue' => 'default']));

        $this->assertEquals(1, Cache::get('visits:home'));
        $this->assertSame(0, Queue::size('default'));
    }

    public function test_delayed_job_moves_to_the_ready_list(): void
    {
        RecordVisit::dispatch('later')->delay(now()->addSeconds(1));
        $this->assertSame(1, $this->rawRedis(0)->zcard('ex:laravel:queues:default:delayed'));

        sleep(2);
        Artisan::call('queue:work', ['--once' => true, '--queue' => 'default']); // migrates, then runs it
        $this->assertEquals(1, Cache::get('visits:later'));
    }

    public function test_rate_limiter_and_redis_throttle(): void
    {
        $this->get('/limited')->assertOk();
        $this->get('/limited')->assertOk();
        $this->get('/limited')->assertOk();
        $this->get('/limited')->assertStatus(429);

        // Redis::throttle runs a Lua script with the server clock.
        $ran = 0;
        for ($i = 0; $i < 3; $i++) {
            Redis::throttle('t')->allow(2)->every(60)->block(0)->then(function () use (&$ran) {
                $ran++;
            }, function () {
            });
        }
        $this->assertSame(2, $ran);

        // Concurrency limiter: one slot, so a nested attempt is refused.
        $nested = null;
        Redis::funnel('f')->limit(1)->then(function () use (&$nested) {
            $nested = Redis::funnel('f')->limit(1)->then(fn () => 'ran', fn () => 'refused');
        });
        $this->assertSame('refused', $nested);
    }

    public function test_pub_sub_and_broadcasting(): void
    {
        // A second connection subscribes to everything; the first publishes.
        $sub = new Client([
            'host' => config('database.redis.default.host'),
            'port' => config('database.redis.default.port'),
            'password' => config('database.redis.default.password'),
        ]);
        $loop = $sub->pubSubLoop();
        $loop->psubscribe('*');
        $this->assertSame('psubscribe', $loop->current()->kind);

        Redis::publish('ex:laravel:chat', 'hello');
        $loop->next();
        $msg = $loop->current();
        $this->assertSame('pmessage', $msg->kind);
        $this->assertSame('hello', $msg->payload);

        // Broadcasting: the Redis broadcaster publishes the event as JSON.
        broadcast(new Ping('hi'));
        $loop->next();
        $msg = $loop->current();
        $this->assertSame('pmessage', $msg->kind);
        $this->assertSame('ex:laravel:demo', $msg->channel); // broadcaster applies the Redis prefix
        $this->assertSame('hi', json_decode($msg->payload, true)['data']['message']);

        $loop->unsubscribe();
    }
}
