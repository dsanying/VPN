package com.dsanying.shadowvpn.app;

import com.getcapacitor.JSArray;
import com.getcapacitor.JSObject;
import java.util.concurrent.CompletableFuture;

/** A primitive invocation is independent of a WebView callback and Activity lifecycle. */
final class NativeCall {
    static final class Failure extends RuntimeException {
        final String code;
        Failure(String message,String code,Throwable cause){super(message,cause);this.code=code;}
        /**
         * 用户可见诊断：保留 cause 链最深处的真实原因。
         * 此前后台桥一律回 "原生操作失败：<code>"，把「配置必须包含 TUN 入站」「未获得VPN授权」
         * 这类唯一可行动的信息全丢了——用户只能看到 VPN_START_FAILED，无法判断该做什么。
         */
        String diagnostic(){
            String own=getMessage()==null||getMessage().trim().isEmpty()?"原生操作失败":getMessage();
            Throwable deepest=getCause();
            while(deepest!=null&&deepest.getCause()!=null&&deepest.getCause()!=deepest)deepest=deepest.getCause();
            String detail=deepest==null?null:deepest.getMessage();
            if(detail==null||detail.trim().isEmpty()||own.contains(detail))return own;
            return own+"："+detail;
        }
    }
    final CompletableFuture<JSObject> completed=new CompletableFuture<>();
    private final JSObject data;
    NativeCall(JSObject data){this.data=data==null ? new JSObject() : data;}
    JSObject getData(){return data;}
    String getString(String name){return data.getString(name);}
    String getString(String name,String fallback){return data.getString(name,fallback);}
    Integer getInt(String name){return data.getInteger(name);}
    Boolean getBoolean(String name,boolean fallback){return data.getBoolean(name,fallback);}
    JSObject getObject(String name){return data.getJSObject(name);}
    JSArray getArray(String name){
        try{return new JSArray(data.getJSONArray(name).toString());}catch(org.json.JSONException error){return null;}
    }
    void resolve(){resolve(new JSObject());}
    void resolve(JSObject value){completed.complete(value);}
    void reject(String message,String code){reject(message,code,null);}
    void reject(String message,Throwable error){reject(message,"NATIVE_OPERATION_FAILED",error);}
    void reject(String message,String code,Throwable error){completed.completeExceptionally(new Failure(message,code,error));}
}
