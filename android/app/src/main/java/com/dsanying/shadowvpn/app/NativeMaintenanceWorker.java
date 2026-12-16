package com.dsanying.shadowvpn.app;

import android.content.Context;
import androidx.annotation.NonNull;
import androidx.work.*;
import java.util.concurrent.TimeUnit;

/** One durable OS wake-up; the shared receipt controls actual six-hour work across restarts. */
public final class NativeMaintenanceWorker extends Worker {
    static final String UNIQUE_NAME="shadowvpn-business-maintenance";
    public NativeMaintenanceWorker(@NonNull Context context,@NonNull WorkerParameters parameters){super(context,parameters);}
    static Operation schedule(Context context){
        PeriodicWorkRequest request=new PeriodicWorkRequest.Builder(NativeMaintenanceWorker.class,6,TimeUnit.HOURS)
            .setInitialDelay(6,TimeUnit.HOURS)
            .setConstraints(new Constraints.Builder().setRequiredNetworkType(NetworkType.CONNECTED).build())
            .build();
        return WorkManager.getInstance(context).enqueueUniquePeriodicWork(UNIQUE_NAME,ExistingPeriodicWorkPolicy.KEEP,request);
    }
    @NonNull @Override public Result doWork(){
        try{
            GoBusinessHost host=GoBusinessHost.get(getApplicationContext()).get(120,TimeUnit.SECONDS);
            if(isStopped())return Result.failure();
            // 维护入口直调合并绑定（TS maintain 语义）；进程内引擎常驻。
            io.nekohasekai.libbox.Libbox.mobileMaintain(); // gobind 同步阻塞调用；Worker 线程自身即后台。
            return Result.success();
        }catch(Exception error){
            // The next scheduled cycle retries. Do not turn provider failure into repeated short polling.
            return Result.failure();
        }
    }
}
