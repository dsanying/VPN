package com.dsanying.shadowvpn.app;
import android.Manifest;
import android.content.pm.PackageManager;
import android.os.Build;
import android.os.Bundle;
import com.getcapacitor.BridgeActivity;
public class MainActivity extends BridgeActivity {
    private static final int REQUEST_NOTIFICATIONS = 4107;
    @Override public void onCreate(Bundle state) {
        registerPlugin(ShadowVpnPlugin.class);
        super.onCreate(state);
        // targetSdk 36:Android 13+ 通知是运行时权限。不请求则 VPN 常驻通知(含「断开」动作)与
        // 内核通知静默不可见——用户失去最主要的 VPN 状态/控制入口。仅首次缺失时请求一次。
        if (Build.VERSION.SDK_INT >= 33
                && checkSelfPermission(Manifest.permission.POST_NOTIFICATIONS) != PackageManager.PERMISSION_GRANTED) {
            requestPermissions(new String[]{Manifest.permission.POST_NOTIFICATIONS}, REQUEST_NOTIFICATIONS);
        }
    }
}
