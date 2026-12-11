package io.github.xjogger.fakekomga115.shell;

import android.content.ContentProvider;
import android.content.ContentResolver;
import android.content.ContentValues;
import android.content.Intent;
import android.database.Cursor;
import android.database.MatrixCursor;
import android.net.Uri;
import android.os.ParcelFileDescriptor;
import android.provider.DocumentsContract;
import android.provider.DocumentsContract.Document;

import org.json.JSONArray;
import org.json.JSONObject;
import org.junit.Before;
import org.junit.Rule;
import org.junit.Test;
import org.junit.rules.TemporaryFolder;
import org.junit.runner.RunWith;
import org.robolectric.Robolectric;
import org.robolectric.RobolectricTestRunner;
import org.robolectric.RuntimeEnvironment;
import org.robolectric.annotation.Config;

import java.io.File;
import java.io.FileInputStream;
import java.io.FileNotFoundException;
import java.io.FileOutputStream;
import java.nio.charset.StandardCharsets;
import java.util.HashMap;
import java.util.Map;
import java.util.concurrent.atomic.AtomicInteger;

import static org.junit.Assert.assertEquals;
import static org.junit.Assert.assertFalse;
import static org.junit.Assert.assertTrue;

@RunWith(RobolectricTestRunner.class)
@Config(sdk = 34)
public class DocumentsTest {
    private static final String AUTHORITY = "io.github.xjogger.fakekomga115.test.docs";
    private static final String TREE_ID = "primary:Comics";

    @Rule
    public final TemporaryFolder temp = new TemporaryFolder();

    private File epubFile;
    private File kepubFile;
    private FakeSafProvider provider;

    @Before
    public void setUp() throws Exception {
        epubFile = new File(temp.getRoot(), "Vol01.epub");
        kepubFile = new File(temp.getRoot(), "Bonus.kepub.epub");
        writeBytes(epubFile, "PK\u0003\u0004epub-random-access-payload");
        writeBytes(kepubFile, "PK\u0003\u0004kepub-random-access-payload");

        provider = Robolectric.setupContentProvider(FakeSafProvider.class, AUTHORITY);
        provider.files.put("doc:vol1", epubFile);
        provider.files.put("doc:kepub", kepubFile);
    }

    @Test
    public void listEnumeratesEpubAndKepubWithoutOpeningDescriptorsAndOpenReturnsSeekableFd() throws Exception {
        Uri treeUri = DocumentsContract.buildTreeDocumentUri(AUTHORITY, TREE_ID);
        ContentResolver resolver = RuntimeEnvironment.getApplication().getContentResolver();
        resolver.takePersistableUriPermission(treeUri, Intent.FLAG_GRANT_READ_URI_PERMISSION);

        Documents documents = new Documents(RuntimeEnvironment.getApplication(), resolver);
        String listedJson = documents.list(treeUri.toString(), "");
        assertEquals("list() must not open file descriptors", 0, provider.openCount.get());

        JSONArray rows = new JSONArray(listedJson);
        assertEquals(2, rows.length());
        JSONObject first = rows.getJSONObject(0);
        JSONObject second = rows.getJSONObject(1);
        assertEquals("Vol01.epub", first.getString("Name"));
        assertFalse(first.getBoolean("IsDir"));
        assertEquals(epubFile.length(), first.getLong("Size"));
        assertEquals("Bonus.kepub.epub", second.getString("Name"));
        assertFalse(second.getBoolean("IsDir"));
        assertEquals(kepubFile.length(), second.getLong("Size"));

        // Verify both .epub and .kepub.epub resolve and open as seekable descriptors without MIME/extension filtering.
        int epubFd = documents.open(treeUri.toString(), "Vol01.epub");
        int kepubFd = documents.open(treeUri.toString(), "Bonus.kepub.epub");
        assertEquals(101, epubFd);
        assertEquals(102, kepubFd);
        assertEquals(2, provider.openCount.get());
        assertEquals(2, provider.verifiedSeekableReads.get());
    }

    private static void writeBytes(File file, String content) throws Exception {
        try (FileOutputStream out = new FileOutputStream(file)) {
            out.write(content.getBytes(StandardCharsets.UTF_8));
        }
    }

    public static final class FakeSafProvider extends ContentProvider {
        final Map<String, File> files = new HashMap<>();
        final AtomicInteger openCount = new AtomicInteger();
        final AtomicInteger verifiedSeekableReads = new AtomicInteger();

        @Override public boolean onCreate() { return true; }

        @Override
        public Cursor query(Uri uri, String[] projection, String selection, String[] selectionArgs, String sortOrder) {
            MatrixCursor cursor = new MatrixCursor(new String[]{
                Document.COLUMN_DOCUMENT_ID,
                Document.COLUMN_DISPLAY_NAME,
                Document.COLUMN_MIME_TYPE,
                Document.COLUMN_SIZE,
                Document.COLUMN_LAST_MODIFIED,
            });
            File epub = files.get("doc:vol1");
            File kepub = files.get("doc:kepub");
            if (epub != null) {
                cursor.addRow(new Object[]{"doc:vol1", "Vol01.epub", "application/epub+zip", epub.length(), 1700000000000L});
            }
            if (kepub != null) {
                cursor.addRow(new Object[]{"doc:kepub", "Bonus.kepub.epub", "application/octet-stream", kepub.length(), 1700000001000L});
            }
            return cursor;
        }

        @Override
        public ParcelFileDescriptor openFile(Uri uri, String mode) throws FileNotFoundException {
            int seq = openCount.incrementAndGet();
            String docId = DocumentsContract.getDocumentId(uri);
            File target = files.get(docId);
            if (target == null) throw new FileNotFoundException(docId);
            ParcelFileDescriptor real = ParcelFileDescriptor.open(target, ParcelFileDescriptor.MODE_READ_ONLY);
            try {
                try (FileInputStream fis = new FileInputStream(real.getFileDescriptor())) {
                    assertEquals(target.length(), fis.getChannel().size());
                    fis.getChannel().position(4);
                    byte[] tail = fis.readAllBytes();
                    assertTrue(new String(tail, StandardCharsets.UTF_8).endsWith("random-access-payload"));
                    verifiedSeekableReads.incrementAndGet();
                }
            } catch (Exception e) {
                throw new RuntimeException(e);
            }
            // Robolectric runs on JVM without ART's FileDescriptor.getOwnerId$(), so stub detachFd() after
            // verifying the underlying ParcelFileDescriptor supports random-access seek and size inspection.
            int syntheticFd = 100 + seq;
            return new ParcelFileDescriptor(real) {
                @Override public int detachFd() {
                    return syntheticFd;
                }
            };
        }

        @Override public String getType(Uri uri) { return "application/octet-stream"; }
        @Override public Uri insert(Uri uri, ContentValues values) { return null; }
        @Override public int delete(Uri uri, String selection, String[] selectionArgs) { return 0; }
        @Override public int update(Uri uri, ContentValues values, String selection, String[] selectionArgs) { return 0; }
    }
}
