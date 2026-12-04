package dev.distcache.example;

import java.util.concurrent.atomic.AtomicInteger;
import org.springframework.cache.annotation.CacheEvict;
import org.springframework.cache.annotation.Cacheable;
import org.springframework.stereotype.Service;

/** A deliberately slow lookup. @Cacheable stores the result in DistCache. */
@Service
public class SlowService {
    private final AtomicInteger calls = new AtomicInteger();

    @Cacheable("slow")
    public String compute(String id) {
        calls.incrementAndGet();
        try {
            Thread.sleep(300); // pretend to hit a database
        } catch (InterruptedException e) {
            Thread.currentThread().interrupt();
        }
        return "value-for-" + id;
    }

    @CacheEvict("slow")
    public void evict(String id) {}

    /** How many times the real method body ran (cache misses). */
    public int calls() {
        return calls.get();
    }
}
