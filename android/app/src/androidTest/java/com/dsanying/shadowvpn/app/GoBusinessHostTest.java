package com.dsanying.shadowvpn.app;

import android.content.Context;
import androidx.test.ext.junit.runners.AndroidJUnit4;
import androidx.test.platform.app.InstrumentationRegistry;
import com.getcapacitor.JSObject;
import java.util.concurrent.TimeUnit;
import org.junit.Test;
import org.junit.runner.RunWith;
import static org.junit.Assert.*;

/**
 * Go 业务引擎（gomobile 门面）instrumented 验收。
 * 取代 JS 引擎宿主测试：视图租约/退订语义随进程内常驻引擎废止，
 * 保留业务契约断言（通道分发、错误形状、能力读取、未知通道拒绝）。
 */
@RunWith(AndroidJUnit4.class)
public final class GoBusinessHostTest {
    @Test public void singletonIsStableAndInvokeDispatchesRealSharedService() throws Exception {
        Context context=InstrumentationRegistry.getInstrumentation().getTargetContext();
        GoBusinessHost first=GoBusinessHost.get(context).get(120,TimeUnit.SECONDS);
        assertSame(first,GoBusinessHost.get(context).get(5,TimeUnit.SECONDS));
        JSObject config=first.invoke(new JSObject().put("channel","config:get")).get(30,TimeUnit.SECONDS);
        assertTrue(config.getBoolean("success",false));
    }

    @Test public void startFailuresCarryTheActionableReasonNotOnlyACode() throws Exception {
        // 回归：失败消息必须带真实原因（后端错误规范 §2），不能折叠成裸 code。
        Context context=InstrumentationRegistry.getInstrumentation().getTargetContext();
        NativeClientPrimitives owner=NativeClientPrimitives.get(context);
        try {
            owner.invoke("start",new JSObject()).get(10,TimeUnit.SECONDS);
            fail("An empty launch must not report success");
        } catch(java.util.concurrent.ExecutionException expected) {
            Throwable failure=expected.getCause();
            assertTrue(failure instanceof NativeCall.Failure);
            String message=failure.getMessage();
            assertTrue("code-specific but not code-only: "+message,message!=null&&message.contains("无效内核配置"));
            assertTrue("real reason survives: "+message,message.contains("缺少有效内核配置"));
            assertEquals("VPN_INVALID_CONFIG",((NativeCall.Failure)failure).code);
        }
    }

    @Test public void primitiveArraysPreserveStructuredPayloads() throws Exception {
        NativeCall call=new NativeCall(new JSObject("{\"topics\":[\"logs\"],\"candidates\":[{\"url\":\"https://example.com/update.apk\"}]}"));
        assertEquals("logs",call.getArray("topics").getString(0));
        assertEquals("https://example.com/update.apk",call.getArray("candidates").getJSONObject(0).getString("url"));
        assertNull(call.getArray("missing"));
    }

    @Test public void unknownChannelReportsFailureWithoutFabricatingSuccess() throws Exception {
        Context context=InstrumentationRegistry.getInstrumentation().getTargetContext();
        GoBusinessHost host=GoBusinessHost.get(context).get(120,TimeUnit.SECONDS);
        JSObject version=host.invoke(new JSObject().put("channel","version:getInfo")).get(30,TimeUnit.SECONDS);
        assertTrue(version.getBoolean("success",false));
        assertEquals("android",version.getJSObject("data").getString("platform"));
        JSObject config=host.invoke(new JSObject().put("channel","config:get")).get(30,TimeUnit.SECONDS);
        assertTrue(config.getBoolean("success",false));
        JSObject unknown=host.invoke(new JSObject().put("channel","fictional:unknown")).get(30,TimeUnit.SECONDS);
        assertFalse("Unknown operations cannot fabricate success",unknown.getBoolean("success",false));
    }

    @Test public void missingChannelIsRejectedAtTheBridge() throws Exception {
        Context context=InstrumentationRegistry.getInstrumentation().getTargetContext();
        GoBusinessHost host=GoBusinessHost.get(context).get(120,TimeUnit.SECONDS);
        try {
            host.invoke(new JSObject()).get(10,TimeUnit.SECONDS);
            fail("A channel-less invoke must be rejected");
        } catch(java.util.concurrent.ExecutionException expected) {
            assertTrue(expected.getCause().getMessage().contains("缺少通道名"));
        }
    }

    @Test public void nativePrimitivesSurviveForegroundDetachmentAndRejectForegroundOnlyActions() throws Exception {
        Context context=InstrumentationRegistry.getInstrumentation().getTargetContext();
        NativeClientPrimitives owner=NativeClientPrimitives.get(context);
        NativeClientPrimitives.Foreground foreground=(method,data)->java.util.concurrent.CompletableFuture.completedFuture(new JSObject());
        owner.attach(foreground);owner.detach(foreground);
        assertSame(owner,NativeClientPrimitives.get(context));
        assertFalse(owner.invoke("status",new JSObject()).get(5,TimeUnit.SECONDS).getBoolean("busy",true));
        try{owner.invoke("importDocument",new JSObject()).get(5,TimeUnit.SECONDS);fail("A missing Activity must not produce a successful document import");}
        catch(java.util.concurrent.ExecutionException expected){assertTrue(expected.getCause() instanceof NativeCall.Failure);}
    }
}
