package io.github.xjogger.fakekomga115.eink

import org.junit.Assert.assertTrue
import org.junit.Test
import java.io.File

/**
 * Guards shared (`src/main`) and E-Ink (`src/eink`) production sources against Java 8
 * Map/Collection default methods and JDK API 24+/26+ packages that evade AGP Lint's Kotlin
 * UAST `NewApi` check and crash at runtime with `NoSuchMethodError` on Android 6.0 (API 23,
 * `eink` flavor `minSdk 23`).
 */
class EinkMinSdk23CompatGuardTest {

    private fun locateAndroidDir(): File {
        var dir: File? = File(System.getProperty("user.dir") ?: ".").absoluteFile
        repeat(6) {
            val cur = dir ?: return@repeat
            if (File(cur, "app/src/main/java").isDirectory && File(cur, "app/src/eink/java").isDirectory) {
                return cur
            }
            if (File(cur, "android/app/src/main/java").isDirectory && File(cur, "android/app/src/eink/java").isDirectory) {
                return File(cur, "android")
            }
            dir = cur.parentFile
        }
        error("Unable to locate android/ directory from user.dir=${System.getProperty("user.dir")}")
    }

    private fun stripCLikeComments(src: String): String {
        val noBlock = src.replace(Regex("""/\*[\s\S]*?\*/"""), " ")
        return noBlock.replace(Regex("""//[^\n]*"""), "")
    }

    @Test
    fun mainAndEinkSourcesAvoidApi24PlusJava8MapAndCollectionMethods() {
        val androidRoot = locateAndroidDir()
        val prodRoots = listOf(
            File(androidRoot, "app/src/main/java"),
            File(androidRoot, "app/src/eink/java"),
        )
        val forbiddenChecks = listOf(
            "Map.putIfAbsent (API 24+)" to Regex("""\.putIfAbsent\s*\("""),
            "Map.computeIfAbsent (API 24+)" to Regex("""\.computeIfAbsent\s*\("""),
            "Map.computeIfPresent (API 24+)" to Regex("""\.computeIfPresent\s*\("""),
            "Map.compute (API 24+)" to Regex("""\.compute\s*\("""),
            "Map.merge (API 24+)" to Regex("""\.merge\s*\("""),
            "Collection.removeIf (API 24+)" to Regex("""\.removeIf\s*\("""),
            "java.util.Optional (API 24+)" to Regex("""\bjava\.util\.Optional\b"""),
            "java.util.stream (API 24+)" to Regex("""\bjava\.util\.stream\b"""),
            "java.time (API 26+)" to Regex("""\bjava\.time\b"""),
            "java.nio.file (API 26+)" to Regex("""\bjava\.nio\.file\b"""),
            "java.util.Base64 (API 26+)" to Regex("""\bjava\.util\.Base64\b"""),
        )

        val violations = mutableListOf<String>()
        var scannedCount = 0

        for (root in prodRoots) {
            assertTrue("Missing Android production source root: ${root.absolutePath}", root.isDirectory)
            root.walkTopDown()
                .filter { it.isFile && (it.name.endsWith(".java") || it.name.endsWith(".kt")) }
                .forEach { file ->
                    scannedCount++
                    val rel = file.relativeTo(androidRoot).path.replace('\\', '/')
                    val codeOnly = stripCLikeComments(file.readText(Charsets.UTF_8))
                    for ((label, regex) in forbiddenChecks) {
                        if (regex.containsMatchIn(codeOnly)) {
                            violations.add("$rel: forbidden $label (minSdk 23 E-Ink incompatible)")
                        }
                    }
                }
        }

        assertTrue("Expected production Android sources to be scanned", scannedCount >= 30)
        assertTrue(
            "Found API 24+/26+ Java 8 methods/packages in minSdk 23 shared/eink Android sources:\n" +
                violations.joinToString("\n"),
            violations.isEmpty(),
        )
    }
}
