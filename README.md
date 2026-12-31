# MTBackup — Telegram MTProto Cloud Backup

**Android • Windows • Intel MacBook** — একই অ্যাপ, একই ইঞ্জিন, একই ড্যাশবোর্ড।

MTBackup সরাসরি **Telegram MTProto** (user client) ব্যবহার করে আপনার নিজের Telegram অ্যাকাউন্টের ক্লাউড স্টোরেজে ফাইল ব্যাকআপ করে। কোনো Bot API নয়, কোনো তৃতীয় পক্ষের সার্ভার নয়।

> সর্বশেষ ভার্সন: **v1.0.1** — অ্যাপের হেডারে/ফুটারে এবং রিলিজ ট্যাগ, টাইটেল ও নোটে ভার্সন দেখা যায়।

## কীভাবে কাজ করে

1. অ্যাপ ইনস্টল/চালু করুন → প্রয়োজনীয় অনুমতি দিন।
2. ফোন নাম্বার দিন (দেশের কোডসহ, যেমন `+8801712345678`) → Telegram-এ আসা কোড লিখুন → ২FA চালু থাকলে পাসওয়ার্ড দিন।
3. লগইন সফল হলেই Telegram-এ একটি প্রাইভেট ভল্ট চ্যানেল **`MTBackup Vault`** স্বয়ংক্রিয়ভাবে তৈরি হয় এবং ব্যাকআপ শুরু হয়ে যায়।
4. নতুন বা পরিবর্তিত ফাইল ডিফল্টভাবে প্রতি **১৫ মিনিটে** স্ক্যান হয়ে Telegram-এ আপলোড হয়। চাইলে “এখনই ব্যাকআপ করুন” বোতামে সাথে সাথে চালানো যায়।

## ডাউনলোড (GitHub Releases)

প্রতিটি রিলিজে তিনটি ফাইল থাকে:

| প্ল্যাটফর্ম | ফাইল | নোট |
|---|---|---|
| Android (8.0+, arm64) | `mtbackup-android.apk` | signed release APK |
| Windows 10/11 (x64) | `mtbackup-windows-amd64.exe` | ডাবল-ক্লিক করুন, ব্রাউজারে ড্যাশবোর্ড খুলবে |
| Intel MacBook (macOS x64) | `mtbackup-macos-intel-amd64` | `chmod +x` করে চালান |

Releases পেজ: <https://github.com/sajjadhossan/mtbackup/releases>

### Android ব্যবহার

- APK ইনস্টল করুন (অজানা সোর্স থেকে ইনস্টল করার অনুমতি দিতে হবে)।
- প্রথম স্ক্রিনে **সব ফাইল অ্যাক্সেস** অনুমতি দিন (এটি ছাড়া `/storage/emulated/0` পড়া যায় না)। নোটিফিকেশন ও ব্যাটারি অপ্টিমাইজেশন বন্ধ করার অনুমতি ঐচ্ছিক তবে সুপারিশকৃত।
- **শুরু করুন →** চাপলে ফোরগ্রাউন্ড সার্ভিসে ইঞ্জিন চালু হয়ে ওয়েব ড্যাশবোর্ড দেখাবে।
- ফোন রিবুট হলে অ্যাপ নিজে থেকেই ইঞ্জিন চালু করে (ব্যাকআপ চালু থাকে)।
- **আপডেট:** নতুন ভার্সনের APK ইনস্টল করলে পুরনো অ্যাপের উপরেই আপডেট বসে (একই signing key, বাড়তি `versionCode`) — আনইনস্টল করার দরকার নেই, লগইন সেশন ও সেটিংস অটুট থাকে।

### Windows ব্যবহার

- `mtbackup-windows-amd64.exe` ডাবল-ক্লিক করুন। একটি কনসোল উইন্ডোতে ইঞ্জিন চলবে এবং ডিফল্ট ব্রাউজারে `http://127.0.0.1:8787` খুলবে (ব্যাকআপ চলাকালীন কনসোল উইন্ডোটি বন্ধ করবেন না)।
- ডিফল্ট ব্যাকআপ ফোল্ডার: `Desktop`, `Documents`, `Downloads`, `Pictures`, `Videos`, `Music` (যেগুলো আছে)। UI থেকে ফোল্ডার যোগ/সরানো যায়।

### Intel MacBook ব্যবহার

```bash
chmod +x mtbackup-macos-intel-amd64
xattr -d com.apple.quarantine mtbackup-macos-intel-amd64 2>/dev/null || true
./mtbackup-macos-intel-amd64
```

ব্রাউজারে ড্যাশবোর্ড খুলবে। ইঞ্জিন বন্ধ করতে টার্মিনালে `Ctrl+C`।

## ড্যাশবোর্ড ফিচার

- **লগইন:** ফোন নাম্বার → কোড → ২FA পাসওয়ার্ড (থাকলে)। বাংলা ইন্টারফেস, অফলাইন (কোনো CDN নেই)।
- **ভল্ট:** প্রাইভেট প্রাইভেট চ্যানেল `MTBackup Vault` (নাম পরিবর্তনযোগ্য) অথবা Saved Messages; চ্যানেল তৈরি না হলে স্বয়ংক্রিয়ভাবে Saved Messages-এ ফলব্যাক।
- **ফাইল ক্যাপশন:**
  `📁 MTBackup/<DeviceName>/<Folder>/<file>` + সাইজ + তারিখ, সাথে মূল ফাইলনেম ও MIME টাইপ।
- **ম্যানিফেস্ট:** `mtbackup-manifest-<device>.json` — সব ব্যাকআপ করা ফাইলের তালিকা (size, mtime, message id)। পুরনো ম্যানিফেস্ট মুছে নতুনটি বসে।
- **ইনক্রিমেন্টাল:** `state.json`-এ path + size + mtime রাখা হয়; অপরিবর্তিত ফাইল আবার আপলোড হয় না।
- **বাদ পড়ে:** লুকানো ফাইল (`.…`, চালু করা যায়), `Android/data`, `Android/obb`, `.thumbnails`, `.trashed`, `LOST.DIR`, `$RECYCLE.BIN`, `System Volume Information`, `.cache`, `.tmp`। ১৯০০ MB-এর বড় ফাইল ডিফল্টভাবে বাদ (সেটিংসে ১–৪০০০ MB)।
- **সেটিংস:** অটো ব্যাকআপ on/off, ইন্টারভাল (মিনিট), শুধু Wi-Fi, লুকানো ফাইল, ম্যানিফেস্ট, ভল্ট মোড, সর্বোচ্চ ফাইল সাইজ, ডিভাইসের নাম, ফোল্ডার তালিকা।
- **লগ:** অ্যাক্টিভিটি লগ (সর্বশেষ ৩০০ লাইন) ড্যাশবোর্ডে লাইভ দেখা যায়।

## নিরাপত্তা ও গোপনীয়তা

- সেশন ফাইল ও `config.json` শুধু আপনার ডিভাইসে (`Android: app files/engine`, Windows: `%AppData%\MTBackup`, macOS: `~/Library/Application Support/MTBackup`) থাকে। ফাইল সরাসরি আপনার Telegram অ্যাকাউন্টে যায় — MTBackup-এর কোনো সার্ভার নেই।
- ডিফল্টভাবে Telegram Desktop-এর পাবলিক API ID/Hash ব্যবহার হয় যাতে শুধু নাম্বার ও কোড দিয়েই লগইন করা যায়। চাইলে লগইন স্ক্রিনের “উন্নত” অংশে অথবা সেটিংসে `my.telegram.org` থেকে নেওয়া নিজের API ID/Hash দেওয়া যায় (সুপারিশকৃত যদি অনেক ডিভাইস ব্যবহার করেন)।
- Android-এ লোকাল ইঞ্জিন শুধু `127.0.0.1`-এ শোনে এবং প্রতিটি রিকোয়েস্টে র‍্যান্ডম টোকেন লাগে; ব্রাউজারে বাইরের কোনো স্ক্রিপ্ট লোড হয় না।
- লগআউট করলে ডিভাইসের সেশন মুছে যায়; Telegram-এ আগে ব্যাকআপ করা ফাইল থেকে যায়।

## সোর্স স্ট্রাকচার

```
engine/                 Go ইঞ্জিন (gotd v0.180.0, MTProto user client)
  main.go config.go manager.go auth.go vault.go backup.go server.go web.go
  web/index.html        এমবেডেড বাংলা ড্যাশবোর্ড (HTML/CSS/JS)
  cacert.pem            এমবেডেড CA bundle (Android-এ সিস্টেম CA না থাকায়)
android/                Kotlin অ্যান্ড্রয়েড অ্যাপ (WebView + ফোরগ্রাউন্ড ইঞ্জিন সার্ভিস)
keystore/               রিলিজ সাইনিং কী (ডেমো কী — নিজের কী দিয়ে প্রতিস্থাপনযোগ্য)
.github/workflows/      GitHub Actions: টেস্ট → ক্রস-কম্পাইল → APK → GitHub Release
VERSION                 রিলিজের বেস ভার্সন (যেমন 1.0.0)
```

### ইঞ্জিন বিল্ড (নিজে করতে চাইলে)

```bash
cd engine
go mod tidy
go test ./...
# Android (arm64, static ELF — Android-এ চালানোর জন্য অবশ্যই static, PIE নয়) — jniLibs হিসেবে প্যাকেজ হয়
CGO_ENABLED=0 GOOS=linux GOARCH=arm64 go build -trimpath -ldflags "-s -w -X main.version=1.0.0" -o build/libmtbackup.so .
# Windows
CGO_ENABLED=0 GOOS=windows GOARCH=amd64 go build -trimpath -ldflags "-s -w -X main.version=1.0.0" -o build/mtbackup-windows-amd64.exe .
# Intel macOS
CGO_ENABLED=0 GOOS=darwin GOARCH=amd64 go build -trimpath -ldflags "-s -w -X main.version=1.0.0" -o build/mtbackup-macos-intel-amd64 .
```

ডেস্কটপে সরাসরি চালানোর জন্য:

```bash
./build/mtbackup-linux-amd64 --no-open --addr 127.0.0.1:8787 --data-dir ./data
```

## রিলিজ প্রসেস (ভার্সন বাম্প)

প্রতিটি রিলিজে ভার্সন বদলাতে হয়:

1. `VERSION` ফাইল আপডেট করুন (যেমন `1.0.1`) এবং `CHANGELOG.md`-এ এন্ট্রি দিন।
2. কমিট করুন, তারপর ট্যাগ পুশ করুন:

```bash
git tag v1.0.1
git push origin v1.0.1
```

ট্যাগ পুশ করলেই GitHub Actions:
- ইঞ্জিন টেস্ট ও তিন প্ল্যাটফর্মের বাইনারি বিল্ড করে (`main.version` ইনজেক্ট),
- `APP_VERSION` থেকে APK-এর `versionName`/`versionCode` সেট করে signed APK বানায়,
- APK-এর `versionName`, সাইনিং ও ভেতরে ইঞ্জিন বাইনারি যাচাই করে,
- **MTBackup v1.0.1** নামে GitHub Release প্রকাশ করে — ট্যাগ, টাইটেল, নোট ও অ্যাপের ভেতরে একই ভার্সন থাকে।

`workflow_dispatch` চালালে রিলিজ হয় না, শুধু বিল্ড আর্টিফ্যাক্ট পাওয়া যায়।

## লাইসেন্স

MIT — দেখুন [LICENSE](LICENSE)।
