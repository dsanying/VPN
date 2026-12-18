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
        assertEquals("android",new org.json.JSONObject(first.capabilities()).getString("platform"));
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

    @Test public void goEngineEmitsClientEventsToSubscribedListeners() throws Exception {
        // 回归：Go 事件经 RuntimeHooks.Emit → MobileBridge.Emit → clientEvent 推送；
        // 切 Go 引擎时曾丢失事件通道，配置变更/连接状态/日志统计全部静默。
        Context context=InstrumentationRegistry.getInstrumentation().getTargetContext();
        GoBusinessHost host=GoBusinessHost.get(context).get(120,TimeUnit.SECONDS);
        JSObject config=host.invoke(new JSObject().put("channel","config:get")).get(30,TimeUnit.SECONDS);
        String original=config.getJSObject("data").optString("proxyMode","global");
        String target="direct".equals(original)?"global":"direct";
        java.util.concurrent.CountDownLatch latch=new java.util.concurrent.CountDownLatch(1);
        java.util.function.Consumer<JSObject> listener=value->{
            if("event:configChanged".equals(value.optString("channel")))latch.countDown();
        };
        assertTrue(host.subscribe(listener));
        try {
            JSObject response=host.invoke(new JSObject("{\"channel\":\"config:updateMode\",\"args\":{\"mode\":\""+target+"\"}}")).get(30,TimeUnit.SECONDS);
            assertTrue(response.getBoolean("success",false));
            assertTrue("configChanged must reach subscribed clientEvent listeners",latch.await(10,TimeUnit.SECONDS));
        } finally {
            host.unsubscribe(listener);
            host.invoke(new JSObject("{\"channel\":\"config:updateMode\",\"args\":{\"mode\":\""+original+"\"}}")).get(30,TimeUnit.SECONDS);
        }
    }

    @Test public void importGenerateAndApplicationListingWorkThroughGoHost() throws Exception {
        Context context=InstrumentationRegistry.getInstrumentation().getTargetContext();
        GoBusinessHost host=GoBusinessHost.get(context).get(120,TimeUnit.SECONDS);
        String link="vless://00000000-0000-4000-8000-000000000001@example.com:443?encryption=none&security=tls&sni=example.com&type=ws&path=%2Fws#Example";
        JSObject parsed=host.invoke(new JSObject().put("channel","localImport:parse")
            .put("args",new JSObject().put("text",link))).get(30,TimeUnit.SECONDS);
        assertTrue(parsed.toString(),parsed.getBoolean("success",false));
        JSObject importData=parsed.getJSObject("data");
        assertEquals("links",importData.getString("format"));
        org.json.JSONArray nodes=importData.getJSONArray("nodes");
        assertEquals(1,nodes.length());
        JSObject generated=host.invoke(new JSObject().put("channel","server:generateUrl")
            .put("args",new JSObject().put("server",nodes.getJSONObject(0)))).get(30,TimeUnit.SECONDS);
        assertTrue(generated.toString(),generated.getBoolean("success",false));
        assertTrue(generated.getString("data").startsWith("vless://"));
        JSObject applications=host.invoke(new JSObject().put("channel","system:listApplications")).get(30,TimeUnit.SECONDS);
        assertTrue(applications.toString(),applications.getBoolean("success",false));
        assertTrue(applications.getJSONArray("data")!=null);
    }

    @Test public void realVpnServiceStartsAndStopsThroughGoKernelControl() throws Exception {
        Context context=InstrumentationRegistry.getInstrumentation().getTargetContext();
        GoBusinessHost host=GoBusinessHost.get(context).get(120,TimeUnit.SECONDS);
        JSObject before=host.invoke(new JSObject().put("channel","config:get")).get(30,TimeUnit.SECONDS);
        JSObject originalConfig=before.getJSObject("data");
        JSObject added=host.invoke(new JSObject().put("channel","server:add").put("args",
            new JSObject().put("name","Example SS").put("protocol","shadowsocks")
                .put("address","127.0.0.1").put("port",8388)
                .put("shadowsocksSettings",new JSObject().put("method","aes-128-gcm").put("password","fictional-password"))))
            .get(30,TimeUnit.SECONDS);
        assertTrue(added.toString(),added.getBoolean("success",false));
        String serverId=added.getJSObject("data").getString("id");
        try {
            JSObject switched=host.invoke(new JSObject().put("channel","server:switch")
                .put("args",new JSObject().put("serverId",serverId))).get(30,TimeUnit.SECONDS);
            assertTrue(switched.toString(),switched.getBoolean("success",false));
            JSObject started=host.invoke(new JSObject().put("channel","proxy:start")).get(120,TimeUnit.SECONDS);
            assertTrue(started.toString(),started.getBoolean("success",false));
            JSObject status=host.invoke(new JSObject().put("channel","proxy:getStatus")).get(30,TimeUnit.SECONDS);
            assertTrue(status.getBoolean("success",false));
            assertTrue("VPN must be running after start",status.getJSObject("data").getBoolean("running",false));
            JSObject stopped=host.invoke(new JSObject().put("channel","proxy:stop")).get(60,TimeUnit.SECONDS);
            assertTrue(stopped.toString(),stopped.getBoolean("success",false));
            JSObject after=host.invoke(new JSObject().put("channel","proxy:getStatus")).get(30,TimeUnit.SECONDS);
            assertFalse(after.getJSObject("data").getBoolean("running",true));
        } finally {
            try { host.invoke(new JSObject().put("channel","proxy:stop")).get(30,TimeUnit.SECONDS); } catch(Exception ignored) { /* already stopped */ }
            host.invoke(new JSObject().put("channel","server:delete")
                .put("args",new JSObject().put("serverId",serverId))).get(30,TimeUnit.SECONDS);
            host.invoke(new JSObject().put("channel","config:save").put("args",originalConfig)).get(30,TimeUnit.SECONDS);
        }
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
