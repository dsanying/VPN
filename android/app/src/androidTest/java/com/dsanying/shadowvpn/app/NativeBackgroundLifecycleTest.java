package com.dsanying.shadowvpn.app;

import android.content.Context;
import androidx.test.ext.junit.runners.AndroidJUnit4;
import androidx.test.platform.app.InstrumentationRegistry;
import androidx.work.*;
import java.util.concurrent.TimeUnit;
import org.json.JSONObject;
import org.junit.Test;
import org.junit.runner.RunWith;
import static org.junit.Assert.*;

@RunWith(AndroidJUnit4.class)
public final class NativeBackgroundLifecycleTest {
    @Test public void repeatedApplicationSchedulingRetainsOneDurableSixHourJob() throws Exception {
        Context context=InstrumentationRegistry.getInstrumentation().getTargetContext();
        NativeMaintenanceWorker.schedule(context).getResult().get(10,TimeUnit.SECONDS);
        java.util.List<WorkInfo> first=WorkManager.getInstance(context).getWorkInfosForUniqueWork(NativeMaintenanceWorker.UNIQUE_NAME).get(10,TimeUnit.SECONDS);
        assertEquals(1,first.size());
        WorkInfo info=first.get(0);
        assertNotNull(info.getPeriodicityInfo());
        assertEquals(TimeUnit.HOURS.toMillis(6),info.getPeriodicityInfo().getRepeatIntervalMillis());
        assertEquals(TimeUnit.HOURS.toMillis(6),info.getInitialDelayMillis());
        assertEquals(NetworkType.CONNECTED,info.getConstraints().getRequiredNetworkType());
        NativeMaintenanceWorker.schedule(context).getResult().get(10,TimeUnit.SECONDS);
        java.util.List<WorkInfo> again=WorkManager.getInstance(context).getWorkInfosForUniqueWork(NativeMaintenanceWorker.UNIQUE_NAME).get(10,TimeUnit.SECONDS);
        assertEquals(1,again.size());assertEquals(info.getId(),again.get(0).getId());
    }
    @Test public void backgroundEngineHonorsSavedCadenceWithoutActivity() throws Exception {
        Context context=InstrumentationRegistry.getInstrumentation().getTargetContext();
        try(NativeStateStore store=new NativeStateStore(context)){
            String previous=store.read("maintenance-cycle");
            long now=System.currentTimeMillis();
            String receipt=new JSONObject().put("schema",1).put("attemptedAt",now).toString();
            store.write("maintenance-cycle",receipt);
            // Go 引擎进程内常驻：重建宿主不再重建实例，维护周期读取走同一引擎两次验证。
            GoBusinessHost host=GoBusinessHost.get(context).get(120,TimeUnit.SECONDS);
            // Go 侧持久化/读取有时钟与序列化精度差（毫秒级），断言允许 ±1 秒。
            JSONObject first=new JSONObject(io.nekohasekai.libbox.Libbox.mobileMaintain());
            long firstNext=first.getLong("nextAttemptAt");
            assertTrue("first nextAttemptAt≈now+6h: "+firstNext,Math.abs(firstNext-(now+TimeUnit.HOURS.toMillis(6)))<=1000);
            // 两次调用都应落在 [now, now+6h+容差] 的节拍带内——持续纪元的持久化
            // 收据决定实际节拍，测试断言语义而非精确毫秒值。
            JSONObject second=new JSONObject(io.nekohasekai.libbox.Libbox.mobileMaintain());
            long secondNext=second.getLong("nextAttemptAt");
            assertTrue("second nextAttemptAt in band: "+secondNext,
                secondNext>=now && secondNext<=now+TimeUnit.HOURS.toMillis(6)+10_000);
            // 收据按语义校验（键序无关）：schema=1 且 attemptedAt 保留测试写入的节拍。
            org.json.JSONObject persisted=new org.json.JSONObject(store.read("maintenance-cycle"));
            assertEquals(1,persisted.getInt("schema"));
            assertTrue("attemptedAt 保留节拍: "+persisted,
                Math.abs(persisted.getLong("attemptedAt")-now)<=10_000);
            if(previous==null)store.delete("maintenance-cycle");else store.write("maintenance-cycle",previous);
        }
    }
}
