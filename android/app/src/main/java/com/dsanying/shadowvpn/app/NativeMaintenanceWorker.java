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
            // 维护入口走共享业务通道；进程内引擎常驻，无需后台释放。
            JSObject receipt=host.invoke(new JSObject().put("channel","maintenance:run")).get(8,TimeUnit.MINUTES);
            return receipt!=null&&receipt.optBoolean("success",false)?Result.success():Result.failure();
        }catch(Exception error){
            // The next scheduled cycle retries. Do not turn provider failure into repeated short polling.
            return Result.failure();
        }
    }
}
