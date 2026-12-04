package dev.distcache.example;

import jakarta.servlet.http.HttpSession;
import java.util.List;
import java.util.Map;
import org.springframework.web.bind.annotation.*;

@RestController
public class ApiController {
    private final SlowService slow;
    private final Leaderboard leaderboard;
    private final Events.Publisher publisher;
    private final Events.Receiver receiver;

    public ApiController(SlowService slow, Leaderboard leaderboard, Events.Publisher publisher, Events.Receiver receiver) {
        this.slow = slow;
        this.leaderboard = leaderboard;
        this.publisher = publisher;
        this.receiver = receiver;
    }

    @GetMapping("/slow/{id}")
    public Map<String, Object> slow(@PathVariable String id) {
        long start = System.nanoTime();
        String value = slow.compute(id);
        return Map.of("value", value, "ms", (System.nanoTime() - start) / 1_000_000, "calls", slow.calls());
    }

    /** The counter lives in the HTTP session, which Spring Session stores in DistCache. */
    @GetMapping("/session/hit")
    public Map<String, Object> hit(HttpSession session) {
        Object old = session.getAttribute("hits");
        int n = (old == null ? 0 : (int) old) + 1;
        session.setAttribute("hits", n);
        return Map.of("hits", n, "sessionId", session.getId());
    }

    @PostMapping("/scores/{player}")
    public Map<String, Object> score(@PathVariable String player, @RequestParam double points) {
        return Map.of("player", player, "score", leaderboard.add(player, points));
    }

    @GetMapping("/leaderboard")
    public List<Leaderboard.Entry> top(@RequestParam(defaultValue = "10") int n) {
        return leaderboard.top(n);
    }

    @PostMapping("/publish")
    public Map<String, Object> publish(@RequestBody String message) {
        return Map.of("receivers", publisher.publish(message));
    }

    @GetMapping("/events")
    public List<String> events() {
        return receiver.received();
    }
}
