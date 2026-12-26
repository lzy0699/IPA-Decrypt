import SwiftUI
#if os(iOS)
import UIKit
#else
import AppKit
#endif

struct AppArtwork: View {
    @ObservedObject private var interfaceLanguage = InterfaceLanguagePreferences.shared
    let app: AppResult
    var size: CGFloat = 56
    var body: some View {
        AsyncImage(url: size > 80 ? app.iconURL : app.thumbnailURL) { phase in
            if let image = phase.image { image.resizable().scaledToFill() }
            else { ZStack { Color.secondary.opacity(0.08); Image(systemName: "app.dashed").font(.system(size: size * 0.4)).foregroundStyle(.secondary) } }
        }
        .frame(width: size, height: size)
        .clipShape(RoundedRectangle(cornerRadius: size * 0.22, style: .continuous))
        .overlay { RoundedRectangle(cornerRadius: size * 0.22).strokeBorder(Color.primary.opacity(0.06), lineWidth: 0.5) }
        .accessibilityHidden(true)
    }
}

struct AppListingLabel: View {
    @ObservedObject private var interfaceLanguage = InterfaceLanguagePreferences.shared
    let app: AppResult
    private var metadata: String {
        var parts: [String] = []
        if let version = app.version { parts.append("v" + version) }
        if let size = app.sizeText { parts.append(size) }
        if let rating = app.ratingText { parts.append("★ " + rating) }
        return parts.joined(separator: " · ")
    }
    var body: some View {
        HStack(spacing: 12) {
            AppArtwork(app: app)
            VStack(alignment: .leading, spacing: 4) {
                Text(app.trackName).font(.headline).foregroundStyle(.primary).lineLimit(2)
                Text(L10n.text(app.categoryText ?? app.bundleId)).font(.subheadline).foregroundStyle(.secondary).lineLimit(1)
                Text(L10n.text(metadata))
                    .font(.caption).foregroundStyle(.secondary).lineLimit(2)
            }
        }.padding(.vertical, 5).frame(maxWidth: .infinity, alignment: .leading)
    }
}

private struct ScreenshotSelection: Identifiable { let url: URL; var id: URL { url } }

#if os(iOS)
private struct StoreLinkShareSheet: UIViewControllerRepresentable {
    let url: URL
    func makeUIViewController(context: Context) -> UIActivityViewController {
        UIActivityViewController(activityItems: [url], applicationActivities: nil)
    }
    func updateUIViewController(_ controller: UIActivityViewController, context: Context) {}
}
#endif

@MainActor struct AppDetailView: View {
    @ObservedObject private var interfaceLanguage = InterfaceLanguagePreferences.shared
    @ObservedObject var model: LocalLab
    let selection: AppSelection
    let onDownload: (AppResult) -> Void
    let onVersions: (AppResult) -> Void
    let onAcquire: (AppResult) -> Void
    @Environment(\.dynamicTypeSize) private var typeSize
    @State private var details: AppResult?
    @State private var loading = false
    @State private var problem: String?
    @State private var expandedDescription = false
    @State private var expandedNotes = false
    @State private var viewing: ScreenshotSelection?
    @State private var tabletPreviews = false
    @State private var sharingStoreLink = false
    private var transferBusy: Bool {
        #if os(macOS)
        false
        #else
        model.action != nil
        #endif
    }
    private var app: AppResult { details ?? selection.app }
    private var storeURL: URL { URL(string: "https://apps.apple.com/\(selection.country.lowercased())/app/id\(app.id)")! }
    private var previewURLs: [URL] {
        let raw = tabletPreviews || (app.screenshotUrls ?? []).isEmpty ? app.ipadScreenshotUrls ?? [] : app.screenshotUrls ?? []
        var seen = Set<URL>()
        return raw.compactMap { URL(string: $0) }.filter { $0.scheme == "https" && $0.host != nil && seen.insert($0).inserted }
    }
    private var surface: Color {
        #if os(iOS)
        Color(uiColor: .secondarySystemGroupedBackground)
        #else
        Color(nsColor: .controlBackgroundColor)
        #endif
    }
    private var background: Color {
        #if os(iOS)
        Color(uiColor: .systemGroupedBackground)
        #else
        Color(nsColor: .windowBackgroundColor)
        #endif
    }
    var body: some View {
        ScrollView {
            VStack(alignment: .leading, spacing: 24) {
                header
                if loading { ProgressView(L10n.text("正在读取应用详情…")).frame(maxWidth: .infinity) }
                if let problem {
                    VStack(alignment: .leading, spacing: 8) {
                        Label(L10n.text(problem), systemImage: "exclamationmark.circle").foregroundStyle(.secondary)
                        Button(L10n.text("重新加载")) { Task { await load() } }
                    }.font(.callout)
                }
                if !app.previews.isEmpty { previews }
                if let notes = app.releaseNotes, !notes.isEmpty { update(notes) }
                if let text = app.appDescription, !text.isEmpty { description(text) }
                information
                Text(L10n.format("详情来自 {0} App Store。商店标示大小与实际下载 IPA 大小可能不同，下载权限由登录账户决定。", [L10n.value(Storefronts.name(selection.country))]))
                    .font(.caption).foregroundStyle(.secondary)
            }.padding(20).frame(maxWidth: 860).frame(maxWidth: .infinity)
        }
        .background(background)
        .navigationTitle(L10n.text("应用详情"))
        #if os(iOS)
        .navigationBarTitleDisplayMode(.inline)
        #endif
        .task(id: selection.id) { await load() }
        .sheet(item: $viewing) { item in
            VStack(spacing: 12) {
                HStack { Spacer(); Button(L10n.text("关闭")) { viewing = nil } }.padding()
                AsyncImage(url: item.url) { phase in
                    if let image = phase.image { image.resizable().scaledToFit() }
                    else if phase.error != nil { Label(L10n.text("截图暂不可用"), systemImage: "photo") }
                    else { ProgressView() }
                }.frame(maxWidth: .infinity, maxHeight: .infinity)
            }.padding(.bottom)
            #if os(macOS)
            .frame(width: 700, height: 740)
            #endif
        }
    }
    private var header: some View {
        VStack(spacing: 18) {
            HStack(alignment: .top, spacing: 16) {
                AppArtwork(app: app, size: 92)
                VStack(alignment: .leading, spacing: 6) {
                    Text(app.trackName).font(.title2.bold()).fixedSize(horizontal: false, vertical: true)
                    if let developer = app.artistName ?? app.sellerName { Text(L10n.text(developer)).font(.subheadline).foregroundStyle(.secondary) }
                    HStack(spacing: 8) {
                        if let version = app.version { Text(L10n.text("版本 ") + L10n.text(version)) }
                        Text(L10n.text(app.priceText))
                    }.font(.caption).foregroundStyle(.secondary)
                    HStack {
                        Button(L10n.text("下载 IPA")) { onDownload(app) }.buttonStyle(.borderedProminent)
                        #if os(iOS)
                        Button { sharingStoreLink = true } label: {
                            Image(systemName: "square.and.arrow.up").frame(minWidth: 30, minHeight: 30)
                        }.buttonStyle(.bordered)
                        .sheet(isPresented: $sharingStoreLink) { StoreLinkShareSheet(url: storeURL) }
                        .help(L10n.text("分享商店链接"))
                        .accessibilityLabel(L10n.text("分享商店链接"))
                        #else
                        ShareLink(item: storeURL) {
                            Image(systemName: "square.and.arrow.up").frame(minWidth: 30, minHeight: 30)
                        }.buttonStyle(.bordered)
                        .help(L10n.text("分享商店链接"))
                        .accessibilityLabel(L10n.text("分享商店链接"))
                        #endif
                        Menu {
                            if app.price == 0 { Button(L10n.text("获取免费授权")) { onAcquire(app) }.disabled(model.action != nil) }
                            Button(L10n.text("复制 App ID")) { copy(String(app.id)) }
                            Button(L10n.text("复制 Bundle ID")) { copy(app.bundleId) }
                        } label: { Image(systemName: "ellipsis.circle").font(.title3).frame(minWidth: 32, minHeight: 32) }
                    }.disabled(transferBusy)
                }
                Spacer(minLength: 0)
            }
            Divider()
            LazyVGrid(columns: Array(repeating: GridItem(.flexible(), spacing: 10, alignment: .top), count: typeSize.isAccessibilitySize ? 2 : 4), spacing: 16) {
                metric("评分", app.ratingText ?? "未评分", app.interfaceRatingCountText ?? "")
                metric("商店大小", app.sizeText ?? "未提供", "")
                metric("兼容性", app.minimumOsVersion.map { $0 + "+" } ?? "未提供", "iOS")
                metric("类别", app.categoryText ?? "未提供", "")
            }
            Divider()
            HStack {
                Label(L10n.text("历史版本"), systemImage: "clock.arrow.circlepath").font(.subheadline.weight(.medium))
                Spacer()
                Button(L10n.text("选择版本"), systemImage: "chevron.right") { onVersions(app) }
                    .font(.subheadline).buttonStyle(.bordered)
            }
            HStack {
                Text(L10n.text("下载账户"))
                Spacer()
                Text(L10n.text(model.activeProfile(beta: false)?.email ?? "尚未登录")).lineLimit(1).truncationMode(.middle)
            }.font(.caption).foregroundStyle(.secondary)
        }.padding(18).background(surface, in: RoundedRectangle(cornerRadius: 18))
    }
    private func metric(_ title: String, _ value: String, _ footnote: String) -> some View {
        VStack(spacing: 5) {
            Text(L10n.text(title)).font(.caption).foregroundStyle(.secondary)
            Text(L10n.text(value)).font(.headline).lineLimit(2).multilineTextAlignment(.center)
            if !footnote.isEmpty { Text(L10n.text(footnote)).font(.caption2).foregroundStyle(.secondary).lineLimit(1) }
        }.frame(maxWidth: .infinity, alignment: .top)
    }
    private var previews: some View {
        VStack(alignment: .leading, spacing: 12) {
            HStack {
                Text(L10n.text("预览")).font(.title3.bold())
                Spacer()
                if !(app.screenshotUrls ?? []).isEmpty && !(app.ipadScreenshotUrls ?? []).isEmpty {
                    Picker(L10n.text("截图设备"), selection: $tabletPreviews) { Text(L10n.text("iPhone")).tag(false); Text(L10n.text("iPad")).tag(true) }
                        .pickerStyle(.segmented).frame(maxWidth: 160)
                }
            }
            ScrollView(.horizontal, showsIndicators: false) {
                LazyHStack(alignment: .top, spacing: 12) {
                    ForEach(Array(previewURLs.enumerated()), id: \.offset) { index, url in LocalizedScope {
                        Button { viewing = ScreenshotSelection(url: url) } label: {
                            AsyncImage(url: url) { phase in
                                if let image = phase.image { image.resizable().scaledToFit() }
                                else if phase.error != nil { Image(systemName: "photo").foregroundStyle(.secondary) }
                                else { ProgressView() }
                            }.frame(width: tabletPreviews ? 300 : 176, height: 365)
                                .background(surface, in: RoundedRectangle(cornerRadius: 14))
                                .clipShape(RoundedRectangle(cornerRadius: 14))
                        }.buttonStyle(.plain).accessibilityLabel(L10n.format("查看第 {0} 张截图", [L10n.value(index + 1)]))
                     }}
                }
            }
        }
    }
    private func update(_ notes: String) -> some View {
        VStack(alignment: .leading, spacing: 10) {
            HStack { Text(L10n.text("本次更新")).font(.title3.bold()); Spacer(); if let date = app.interfaceStoreDate { Text(L10n.text(date)).font(.caption).foregroundStyle(.secondary) } }
            if let version = app.version { Text(L10n.text("版本 ") + L10n.text(version)).font(.subheadline).foregroundStyle(.secondary) }
            Text(L10n.text(notes)).font(.body).lineLimit(expandedNotes ? nil : 5).textSelection(.enabled)
            Button(L10n.text(expandedNotes ? "收起" : "展开更新说明")) { expandedNotes.toggle() }.font(.subheadline)
        }
    }
    private func description(_ text: String) -> some View {
        VStack(alignment: .leading, spacing: 10) {
            Text(L10n.text("关于此应用")).font(.title3.bold())
            Text(L10n.text(text)).font(.body).lineLimit(expandedDescription ? nil : 6).textSelection(.enabled)
            Button(L10n.text(expandedDescription ? "收起" : "展开应用介绍")) { expandedDescription.toggle() }.font(.subheadline)
        }
    }
    private var information: some View {
        VStack(alignment: .leading, spacing: 12) {
            Text(L10n.text("信息")).font(.title3.bold())
            VStack(spacing: 12) {
                info("App ID", String(app.id))
                info("Bundle ID", app.bundleId)
                if let seller = app.sellerName { Divider(); info("提供者", seller) }
                if let age = app.contentAdvisoryRating { Divider(); info("年龄分级", age) }
                if let languages = app.languageCodesISO2A, !languages.isEmpty {
                    Divider(); info("语言", L10n.joined(Array(NSOrderedSet(array: languages.map {
                        L10n.locale.localizedString(forIdentifier: $0) ?? $0
                    })).compactMap { $0 as? String }))
                }
                Divider(); Link(destination: storeURL) { Label(L10n.text("在 App Store 查看"), systemImage: "arrow.up.right.square").frame(maxWidth: .infinity, alignment: .leading) }
            }.padding(16).background(surface, in: RoundedRectangle(cornerRadius: 16))
        }
    }
    private func info(_ key: String, _ value: String) -> some View {
        HStack(alignment: .top, spacing: 20) { Text(L10n.text(key)).foregroundStyle(.secondary); Spacer(minLength: 0); Text(L10n.text(value)).multilineTextAlignment(.trailing).textSelection(.enabled) }.font(.subheadline)
    }
    private func load() async {
        loading = true; problem = nil
        defer { loading = false }
        do { let value = try await AppCatalog.detail(selection.app.id, country: selection.country); if !Task.isCancelled { details = value } }
        catch { if !Task.isCancelled { problem = model.friendly(error) } }
    }
    private func copy(_ text: String) {
        #if os(iOS)
        UIPasteboard.general.string = text
        #else
        NSPasteboard.general.clearContents(); NSPasteboard.general.setString(text, forType: .string)
        #endif
    }
}

private extension AppResult {
    var interfaceRatingCountText: String? {
        guard let count = userRatingCount, count >= 0 else { return nil }
        return count.formatted(.number.notation(.compactName).locale(L10n.locale)) + L10n.text(" 个评分")
    }
    var interfaceStoreDate: String? {
        guard let raw = currentVersionReleaseDate, let date = ISO8601DateFormatter().date(from: raw) else { return nil }
        return date.formatted(.dateTime.year().month(.abbreviated).day().locale(L10n.locale))
    }
}
