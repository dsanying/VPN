package com.dsanying.shadowvpn.app;

import android.Manifest;
import android.content.pm.PackageManager;
import android.os.Build;
import android.os.Bundle;
import android.os.Handler;
import android.os.Looper;
import android.webkit.RenderProcessGoneDetail;
import android.webkit.WebView;
import com.getcapacitor.BridgeActivity;
import com.getcapacitor.WebViewListener;

public class MainActivity extends BridgeActivity {
    private static final int REQUEST_NOTIFICATIONS = 4107;
    private static final long RENDERER_PING_TIMEOUT_MS = 5000;
    private final Handler mainHandler = new Handler(Looper.getMainLooper());
    private boolean pageLoaded;
    private boolean rendererGone;
    private boolean pausedOnce;
    private boolean resumed;
    private int livenessGeneration;
    private Runnable recoveryRunnable;
    private Runnable pingTimeout;

    @Override public void onCreate(Bundle state) {
        registerPlugin(ShadowVpnPlugin.class);
        bridgeBuilder.addWebViewListener(new WebViewListener() {
            @Override public void onPageLoaded(WebView webView) { pageLoaded = true; }
            @Override public boolean onRenderProcessGone(WebView webView, RenderProcessGoneDetail detail) {
                // 系统可能在后台回收 WebView 渲染进程；返回 false 会连整个应用进程（含 VPN 前台服务）
                // 一起被结束，部分 WebView 则停在无法恢复的黑屏。标记后重建 Activity/WebView。
                rendererGone = true;
                if (resumed) recoverRenderer();
                return true;
            }
        });
        super.onCreate(state);
        // targetSdk 36:Android 13+ 通知是运行时权限。不请求则 VPN 常驻通知(含「断开」动作)与
        // 内核通知静默不可见——用户失去最主要的 VPN 状态/控制入口。仅首次缺失时请求一次。
        if (Build.VERSION.SDK_INT >= 33
                && checkSelfPermission(Manifest.permission.POST_NOTIFICATIONS) != PackageManager.PERMISSION_GRANTED) {
            requestPermissions(new String[]{Manifest.permission.POST_NOTIFICATIONS}, REQUEST_NOTIFICATIONS);
        }
    }

    private void recoverRenderer() {
        if (isFinishing() || isDestroyed() || recoveryRunnable != null) return;
        recoveryRunnable = () -> {
            recoveryRunnable = null;
            if (isFinishing() || isDestroyed()) return;
            rendererGone = false;
            recreate();
        };
        mainHandler.post(recoveryRunnable);
    }

    private void cancelRecovery() {
        if (recoveryRunnable != null) { mainHandler.removeCallbacks(recoveryRunnable); recoveryRunnable = null; }
        if (pingTimeout != null) { mainHandler.removeCallbacks(pingTimeout); pingTimeout = null; }
    }

    @Override public void onResume() {
        super.onResume();
        resumed = true;
        if (rendererGone) { recoverRenderer(); return; }
        if (!pausedOnce) return;
        pausedOnce = false;
        if (!pageLoaded || bridge == null || bridge.getWebView() == null) return;
        WebView webView = bridge.getWebView();
        // 部分设备后台回收 GPU 上下文后表面不会自动重绘；先主动失效一次。
        webView.invalidate();
        webView.requestLayout();
        final int generation = ++livenessGeneration;
        final WebView expected = webView;
        pingTimeout = () -> {
            pingTimeout = null;
            if (generation != livenessGeneration || !resumed || isFinishing() || isDestroyed()) return;
            if (bridge == null || bridge.getWebView() != expected) return;
            rendererGone = true;
            recoverRenderer();
        };
        mainHandler.postDelayed(pingTimeout, RENDERER_PING_TIMEOUT_MS);
        try {
            // 渲染进程已死/卡死时 evaluateJavascript 不回调或返回 null：超时后重建；
            // 正常返回则取消超时，不打断页面状态。
            expected.evaluateJavascript("1", result -> {
                if (generation != livenessGeneration || !resumed) return;
                if (result == null || result.trim().isEmpty() || "null".equals(result.trim())) return;
                if (pingTimeout != null) { mainHandler.removeCallbacks(pingTimeout); pingTimeout = null; }
            });
        } catch (RuntimeException error) {
            rendererGone = true;
            recoverRenderer();
        }
    }

    @Override public void onPause() {
        resumed = false;
        pausedOnce = true;
        livenessGeneration++;
        cancelRecovery();
        super.onPause();
    }

    @Override public void onDestroy() {
        livenessGeneration++;
        cancelRecovery();
        super.onDestroy();
    }
}
