package com.dsanying.shadowvpn.app;

import android.content.Context;
import io.nekohasekai.libbox.Libbox;
import com.getcapacitor.JSObject;
import java.util.concurrent.CompletableFuture;
import java.util.concurrent.ExecutorService;
import java.util.concurrent.Executors;
import org.json.JSONObject;

/**
 * GoBusinessHost：Go 业务门面（gomobile）装配点。替代 NativeBusinessHost 的
 * JS 引擎：ShadowHost.invokeClient 的 JSON 请求直接进 Go App.invoke；
 * 内核控制面（start/stop/status/receipt/check）在 Go 侧进程内直控，不再跨桥。
 *
 * 桥形状与 Go core/mobile.HostBridge 一一对应：
 *   invoke(method, requestJson) -> resultJson (throws = 原语错误)
 *   listen(event, listener)     -> 0 成功
 */
final class GoBusinessHost implements AutoCloseable {
    private static CompletableFuture<GoBusinessHost> singleton;
    static synchronized CompletableFuture<GoBusinessHost> get(Context context) {
        if (singleton != null && singleton.isDone() && !singleton.isCompletedExceptionally()) {
            GoBusinessHost existing = singleton.getNow(null);
            if (existing != null && !existing.closed) return singleton;
            singleton = null;
        }
        if (singleton == null) {
            GoBusinessHost host = new GoBusinessHost(context.getApplicationContext());
            CompletableFuture<GoBusinessHost> created = host.ready;
            singleton = created;
            created.whenComplete((value, error) -> {
                if (error != null) synchronized (GoBusinessHost.class) { if (singleton == created) singleton = null; }
            });
            return created;
        }
        return singleton;
    }

    private final Context context;
    private final NativeClientPrimitives primitives;
    private final NativeStateStore store;
    private final ExecutorService bridgeWorker = Executors.newSingleThreadExecutor();
    private final ExecutorService eventQueue = Executors.newSingleThreadExecutor();
    private final CompletableFuture<GoBusinessHost> ready = new CompletableFuture<>();
    private volatile boolean engineReady;
    private volatile boolean closed;

    private GoBusinessHost(Context context) {
        this.context = context.getApplicationContext();
        this.primitives = NativeClientPrimitives.get(this.context);
        this.store = new NativeStateStore(this.context);
        bridgeWorker.execute(() -> {
            try {
                // 单 AAR 合并绑定：libgojni 并入 libbox.so，无双 go runtime 冲突。
                // 内核状态目录与 NativeRuntime 同源（app 私有 files/core）。
                Libbox.mobileSetStateDirectory(
                    new java.io.File(this.context.getFilesDir(), "core").getAbsolutePath());
                // 密钥语义对齐 TS：留空由 Go 侧首次种子随机生成并随 config 固化。
                Libbox.mobileSetBridge(new PrimitivesBridge());
                Libbox.mobileInitialize();
                engineReady = true;
                ready.complete(this);
            } catch (Throwable error) {
                ready.completeExceptionally(new IllegalStateException("Go 业务引擎初始化失败", error));
                close();
            }
        });
    }

    CompletableFuture<GoBusinessHost> bootstrap() { return ready; }

    CompletableFuture<JSObject> invoke(JSObject data) {
        return invoke(data, "native-test");
    }

    CompletableFuture<JSObject> invoke(JSObject data, String viewOwner) {
        CompletableFuture<JSObject> result = new CompletableFuture<>();
        if (closed) { result.completeExceptionally(new IllegalStateException("Go 业务引擎已关闭")); return result; }
        bridgeWorker.execute(() -> {
            if (closed) { result.completeExceptionally(new IllegalStateException("Go 业务引擎已关闭")); return; }
            try {
                // 渲染端形状: clientInvoke({channel, args}) → 转发 Libbox.mobileInvoke。
                String channel = data == null ? null : data.getString("channel");
                if (channel == null || channel.trim().isEmpty()) {
                    result.completeExceptionally(new NativeCall.Failure("缺少通道名", "BUSINESS_BAD_REQUEST", null));
                    return;
                }
                Object args = data == null ? null : data.opt("args");
                String argsJson = args == null ? "null" : args.toString();
                String raw = Libbox.mobileInvoke(channel, argsJson);
                JSONObject parsed = new JSONObject(raw);
                result.complete(JSObject.fromJSONObject(parsed));
            } catch (Exception error) {
                result.completeExceptionally(new NativeCall.Failure(
                    error.getMessage() == null || error.getMessage().trim().isEmpty() ? "客户端操作失败" : error.getMessage(),
                    "BUSINESS_INVOKE_FAILED", error));
            }
        });
        return result;
    }

    synchronized void releaseBackground() { /* 与 JS 宿主不同：Go 引擎进程内常驻，无空闲回收 */ }

    @Override public synchronized void close() {
        if (closed) return;
        closed = true;
        bridgeWorker.shutdown();
        eventQueue.shutdown();
        if (!ready.isDone()) ready.completeExceptionally(new IllegalStateException("Go 业务引擎已关闭"));
    }

    /** 原语桥：Go NativeHost 原语面 → NativeClientPrimitives 现有实现。 */
    private final class PrimitivesBridge implements io.nekohasekai.libbox.MobileBridge {
        @Override public String invoke(String method, String request) throws Exception {
            JSObject data;
            try {
                data = request == null || "null".equals(request) ? new JSObject() : JSObject.fromJSONObject(new JSONObject(request));
            } catch (Exception error) {
                throw new NativeCall.Failure("载荷不是合法 JSON", "NATIVE_BAD_REQUEST", error);
            }
            CompletableFuture<JSObject> pending = primitives.invoke(method, data);
            JSObject value = pending.get(60, java.util.concurrent.TimeUnit.SECONDS);
            return value == null ? "null" : value.toString();
        }

        @Override public long listen(String event, io.nekohasekai.libbox.MobileEventListener listener) {
            // business 侧按事件名订阅后消费 data 本体（CoreStatus/网络身份/内核日志）。
            // 回调必须离开 publish 调用线程：Go 订阅方在持锁路径注册监听，同步回调
            // 会自死锁（TS 原语义经 promise 链异步派发；此处单线程队列等价）。
            primitives.subscribe(envelope -> {
                if (!event.equals(envelope.optString("event"))) return;
                eventQueue.execute(() -> {
                    try {
                        Object data = envelope.opt("data");
                        listener.onEvent(data == null ? "null" : data.toString());
                    } catch (RuntimeException ignored) { /* 单事件失败不断链 */ }
                });
            });
            return 0;
        }
    }
}
