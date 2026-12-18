package com.dsanying.shadowvpn.app;

import android.content.Context;
import io.nekohasekai.libbox.Libbox;
import com.getcapacitor.JSObject;
import java.util.concurrent.CompletableFuture;
import java.util.concurrent.CopyOnWriteArraySet;
import java.util.concurrent.ExecutorService;
import java.util.concurrent.Executors;
import java.util.function.Consumer;
import org.json.JSONObject;

/**
 * GoBusinessHost：Go 业务门面（gomobile）装配点，替代 NativeBusinessHost 的
 * JS 引擎：渲染端 clientInvoke JSON 请求直接进 Go App.invoke。
 * 内核控制面（start/stop/status/receipt/check）经桥委托给 NativeClientPrimitives
 * + VpnService/NativeRuntime（真机 TUN 只能由 VpnService 建立，Go 进程内 runtime
 * 的 tun 只是 localhost mixed 替身）。业务事件（configChanged、proxy 起停/错误、
 * stats/日志）由 Go RuntimeHooks.Emit 反向推送，经 subscribe 监听器转成 clientEvent。
 *
 * 桥形状与 Go core/mobile.HostBridge / libbox.MobileBridge 对应：
 *   invoke(method, requestJson) -> resultJson (throws = 原语错误)
 *   listen(event, listener)     -> 0 成功
 *   emit(channel, dataJson)     -> 业务事件反向推送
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
    // clientEvent 推送队列：独立于 bridgeWorker/eventQueue，避免 Go emit 在
    // clientInvoke 持待处理调用时重入 JS，也避免与状态回调队列互锁。
    private final ExecutorService clientEvents = Executors.newSingleThreadExecutor();
    private final CopyOnWriteArraySet<Consumer<JSObject>> listeners = new CopyOnWriteArraySet<>();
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

    /** 宿主能力 JSON（渲染端 installClientHost / 移动运行时依赖）。 */
    String capabilities() throws Exception { return Libbox.mobileCapabilities(); }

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
                // 实时流订阅按视图归属计数：viewOwner 由宿主注入 args（与旧 headless 契约一致）。
                if ("stats:subscribe".equals(channel) || "stats:unsubscribe".equals(channel)) {
                    JSONObject argsObject = args instanceof JSONObject
                        ? (JSONObject) args : new JSONObject();
                    argsObject.put("viewOwner", viewOwner);
                    args = argsObject;
                }
                String argsJson;
                if (args == null || args == JSONObject.NULL) argsJson = "null";
                else if (args instanceof String) argsJson = JSONObject.quote((String) args);
                else argsJson = args.toString();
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

    /** 视图关闭/重连：释放该视图持有的实时流订阅（经 bridgeWorker 串行，排空已接收调用）。 */
    void releaseView(String owner) {
        if (closed || owner == null || owner.trim().isEmpty()) return;
        try {
            bridgeWorker.execute(() -> {
                try { Libbox.mobileReleaseView(owner); } catch (Exception ignored) { /* 引擎未就绪或已关闭 */ }
            });
        } catch (java.util.concurrent.RejectedExecutionException ignored) { /* 关闭竞态 */ }
    }

    /** 订阅业务事件（clientEvent {channel,data}）。返回 false 表示引擎已关闭。 */
    synchronized boolean subscribe(Consumer<JSObject> listener) {
        if (closed) return false;
        listeners.add(listener);
        return true;
    }

    synchronized void unsubscribe(Consumer<JSObject> listener) {
        listeners.remove(listener);
    }

    private void dispatchClientEvent(String channel, String data) {
        if (closed || listeners.isEmpty()) return;
        Object parsed;
        try {
            parsed = new JSONObject("{\"data\":" + (data == null ? "null" : data) + "}").opt("data");
        } catch (Exception error) {
            parsed = data;
        }
        JSObject envelope = new JSObject();
        envelope.put("channel", channel);
        envelope.put("data", parsed);
        try {
            clientEvents.execute(() -> {
                if (closed) return;
                for (Consumer<JSObject> listener : listeners) {
                    try { listener.accept(envelope); } catch (RuntimeException ignored) { /* 单监听失败不断链 */ }
                }
            });
        } catch (java.util.concurrent.RejectedExecutionException ignored) { /* 关闭竞态 */ }
    }

    @Override public synchronized void close() {
        if (closed) return;
        closed = true;
        listeners.clear();
        bridgeWorker.shutdown();
        eventQueue.shutdown();
        clientEvents.shutdown();
        if (!ready.isDone()) ready.completeExceptionally(new IllegalStateException("Go 业务引擎已关闭"));
    }

    /** gomobile 反向回调经 Throwable.toString() 取错误文本：覆写 toString 避免泄露 Java 类名前缀。 */
    private static final class BridgeFailure extends RuntimeException {
        BridgeFailure(String message, Throwable cause) { super(message, cause); }
        @Override public String toString() { return getMessage() == null ? "" : getMessage(); }
    }

    /** 原语桥：Go NativeHost 原语面 → NativeClientPrimitives 现有实现。 */
    private final class PrimitivesBridge implements io.nekohasekai.libbox.MobileBridge {
        @Override public String invoke(String method, String request) throws Exception {
            JSObject data;
            try {
                data = request == null || "null".equals(request) ? new JSObject() : JSObject.fromJSONObject(new JSONObject(request));
            } catch (Exception error) {
                throw new BridgeFailure("载荷不是合法 JSON", error);
            }
            CompletableFuture<JSObject> pending = primitives.invoke(method, data);
            // start/VPN 授权/系统文件选择器可能等待用户操作，时间不可控：放宽到 5 分钟。
            long timeout = ("start".equals(method) || "requestVpnPermission".equals(method)
                || "exportDocument".equals(method) || "importDocument".equals(method)) ? 300 : 60;
            try {
                JSObject value = pending.get(timeout, java.util.concurrent.TimeUnit.SECONDS);
                return value == null ? "null" : value.toString();
            } catch (java.util.concurrent.ExecutionException failure) {
                Throwable cause = failure.getCause();
                if (cause instanceof NativeCall.Failure) {
                    throw new BridgeFailure(((NativeCall.Failure) cause).diagnostic(), cause);
                }
                Throwable deepest = cause;
                while (deepest != null && deepest.getCause() != null && deepest.getCause() != deepest) deepest = deepest.getCause();
                String message = deepest != null && deepest.getMessage() != null && !deepest.getMessage().trim().isEmpty()
                    ? deepest.getMessage()
                    : cause != null && cause.getMessage() != null ? cause.getMessage() : method + " 失败";
                throw new BridgeFailure(message, cause);
            } catch (java.util.concurrent.TimeoutException failure) {
                throw new BridgeFailure("原生操作超时: " + method, failure);
            }
        }

        @Override public void emit(String channel, String data) {
            dispatchClientEvent(channel, data);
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
