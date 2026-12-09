package sandboxtest

import (
	"archive/zip"
	"bytes"
	"encoding/binary"
	"maps"
	"os"
	"path/filepath"
	"slices"
	"testing"
)

// DependencyCacheMarker is the contents of a readable file in the fixture
// caches.
const DependencyCacheMarker = "fixture-file-in-a-dependency-cache"

// FixtureClass is the class in the fixture archives and class file.
const FixtureClass = "com.example.Fixture"

// DependencyCaches is a fixture ~/.m2/repository and ~/.gradle/caches in a
// fixture home directory, next to the credential files that stay
// unreadable. The tests never touch the user's real caches.
type DependencyCaches struct {
	// Repository and Gradle are the caches as created, below Home.
	Repository, Gradle string
	// Jar is an archive in the Maven repository holding FixtureClass and a
	// file README.txt with DependencyCacheMarker; GradleJar the same in
	// Gradle's caches; Class the class file of FixtureClass in the Maven
	// repository; Text a plain file with DependencyCacheMarker.
	Jar, GradleJar, Class, Text string
	// Settings are ~/.m2/settings.xml, ~/.m2/settings-security.xml and
	// ~/.gradle/gradle.properties, each holding BuildCredentialMarker.
	Settings []string
}

// NewDependencyCaches creates the caches and credential files in home.
func NewDependencyCaches(t *testing.T, home string) DependencyCaches {
	t.Helper()
	caches := DependencyCaches{
		Repository: filepath.Join(home, ".m2", "repository"),
		Gradle:     filepath.Join(home, ".gradle", "caches"),
	}
	artifact := filepath.Join(caches.Repository, "com", "example", "fixture", "1.0")
	caches.Jar = filepath.Join(artifact, "fixture-1.0.jar")
	caches.Class = filepath.Join(artifact, "Fixture.class")
	caches.Text = filepath.Join(artifact, "fixture-1.0.pom")
	caches.GradleJar = filepath.Join(caches.Gradle, "modules-2", "files-2.1", "com.example", "fixture-1.0.jar")
	caches.Settings = []string{
		filepath.Join(home, ".m2", "settings.xml"), filepath.Join(home, ".m2", "settings-security.xml"),
		filepath.Join(home, ".gradle", "gradle.properties"),
	}

	class := ClassFile("com/example/Fixture")
	archive := jar(t, map[string][]byte{
		"META-INF/MANIFEST.MF": []byte("Manifest-Version: 1.0\n"), "README.txt": []byte(DependencyCacheMarker + "\n"),
		"com/example/Fixture.class": class,
	})
	files := map[string][]byte{
		caches.Jar: archive, caches.GradleJar: archive, caches.Class: class, caches.Text: []byte(DependencyCacheMarker + "\n"),
	}
	for _, settings := range caches.Settings {
		files[settings] = []byte(BuildCredentialMarker + "\n")
	}
	for path, contents := range files {
		if err := os.MkdirAll(filepath.Dir(path), 0700); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(path, contents, 0600); err != nil {
			t.Fatal(err)
		}
	}
	return caches
}

// ClassFile returns a minimal class file of a public class named name (in
// internal form, "com/example/Fixture") that extends java.lang.Object and
// has no members, for javap.
func ClassFile(name string) []byte {
	var class bytes.Buffer
	write := func(values ...any) {
		for _, value := range values {
			_ = binary.Write(&class, binary.BigEndian, value)
		}
	}
	utf8 := func(text string) {
		write(uint8(1), uint16(len(text)))
		class.WriteString(text)
	}
	// Magic, minor and major version (Java 8), five constant pool slots.
	write(uint32(0xCAFEBABE), uint16(0), uint16(52), uint16(5))
	write(uint8(7), uint16(2))
	utf8(name)
	write(uint8(7), uint16(4))
	utf8("java/lang/Object")
	// Public super class, this class, super class; no interfaces, fields,
	// methods or attributes.
	write(uint16(0x0021), uint16(1), uint16(3), uint16(0), uint16(0), uint16(0), uint16(0))
	return class.Bytes()
}

func jar(t *testing.T, entries map[string][]byte) []byte {
	t.Helper()
	var archive bytes.Buffer
	writer := zip.NewWriter(&archive)
	for _, name := range slices.Sorted(maps.Keys(entries)) {
		entry, err := writer.Create(name)
		if err != nil {
			t.Fatal(err)
		}
		if _, err := entry.Write(entries[name]); err != nil {
			t.Fatal(err)
		}
	}
	if err := writer.Close(); err != nil {
		t.Fatal(err)
	}
	return archive.Bytes()
}
