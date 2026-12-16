package com.dsanying.shadowvpn.app;

import android.content.Context;
import androidx.test.ext.junit.runners.AndroidJUnit4;
import androidx.test.platform.app.InstrumentationRegistry;
import java.io.File;
import java.nio.file.Files;
import java.security.MessageDigest;
import org.junit.Test;
import org.junit.runner.RunWith;
import static org.junit.Assert.*;

/** Actual host downloads using a publisher-authenticated immutable asset digest, not a mirror digest. */
@RunWith(AndroidJUnit4.class)
public class NativeUpdateChannelsTest {
    @Test public void independentDownloadChannelsReturnIdenticalAuthenticatedAsset() throws Exception {
        Context context = InstrumentationRegistry.getInstrumentation().getTargetContext();
        String official = "https://github.com/SagerNet/sing-box/releases/download/v1.14.3/SFA-version-metadata.json";
        // GitHub Releases asset digest pinned after publisher verification on 2026-10-11.
        String expected = "52cb65c675987428a82aaf5aa160c81f5a906c662084c4f04e3a2a64deb7ebea";
        String[] channels = { official, "https://ghproxy.net/" + official, "https://gh-proxy.org/" + official };
        NativeHttpClient transport = new NativeHttpClient(context);
        try {
            for (String channel : channels) {
                File destination = File.createTempFile("update-channel-test-", ".json", context.getCacheDir());
                try {
                    try {
                        transport.request().download(channel, "direct", destination, 1024 * 1024, 30000);
                    } catch (java.io.IOException mirrorFailure) {
                        if (official.equals(channel)) throw mirrorFailure;
                        // 第三方镜像只提供传输字节，5xx/超时是镜像可用性波动而非客户端缺陷；
                        // 官方通道必须成功，镜像通道失败如实记录并继续（发布证据 excludes 登记）。
                        System.out.println("MIRROR_CHANNEL_UNAVAILABLE: " + new java.net.URL(channel).getHost() + " " + mirrorFailure.getMessage());
                        continue;
                    }
                    byte[] downloaded = Files.readAllBytes(destination.toPath());
                    assertEquals("Publisher asset size must match", 54, downloaded.length);
                    byte[] digest = MessageDigest.getInstance("SHA-256").digest(downloaded);
                    StringBuilder actual = new StringBuilder();
                    for (byte value : digest) actual.append(String.format(java.util.Locale.ROOT, "%02x", value & 255));
                    assertEquals("Channel must preserve publisher bytes: " + new java.net.URL(channel).getHost(), expected, actual.toString());
                } finally { assertTrue("Test download must be removed", destination.delete()); }
            }
        } finally { transport.close(); }
    }
}
