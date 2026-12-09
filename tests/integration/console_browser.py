"""Click the page registered by the isolated CPA host in console_test.go."""
import shutil
import sys
from urllib.parse import urlsplit

from playwright.sync_api import expect, sync_playwright


def exercise(url):
    target = urlsplit(url)
    if target.scheme != "http" or target.hostname != "127.0.0.1" or not target.port:
        raise ValueError("this smoke test only accepts the local synthetic CPA fixture")
    with sync_playwright() as playwright:
        browser = playwright.chromium.launch(executable_path=shutil.which("chromium"), headless=True)
        page = browser.new_page(viewport={"width": 390, "height": 844})
        page.set_default_timeout(6500)
        page.route("**/*", lambda route: route.continue_() if urlsplit(route.request.url).netloc == target.netloc else route.abort())
        pageerrors = []
        page.on("pageerror", lambda err: pageerrors.append(str(err)))
        page.goto(url)
        page.get_by_label("CPA 管理密钥", exact=True).fill("test-manager")
        page.get_by_role("button", name="查看 Codex 账号").click()
        sources, bindings = page.locator("#sources"), page.locator("#bindings")
        expect(sources).to_contain_text("codex-source.json")
        sources.get_by_role("button", name="绑定到 Aeon").click()
        expect(page.locator("#notice")).to_contain_text("绑定成功")
        expect(bindings).to_contain_text("codex-source.json")
        expect(sources.get_by_role("button", name="绑定到 Aeon")).to_have_count(0)
        # Model registration is asynchronous: use the same refresh action as a user.
        model = page.locator("#model-list")
        if "codex-aeon/smoke-discovered" not in model.inner_text():
            bindings.get_by_role("button", name="查看模型").click()
        expect(model).to_contain_text("codex-aeon/smoke-discovered")
        bindings.get_by_role("button", name="检查上游").click()
        expect(page.locator("#notice")).to_contain_text("云端返回 1")
        page.once("dialog", lambda dialog: dialog.accept())
        bindings.get_by_role("button", name="停用绑定").click()
        expect(bindings.get_by_role("button", name="启用绑定")).to_be_visible()
        expect(sources).not_to_contain_text("原 Codex 账号已停用")
        bindings.get_by_role("button", name="启用绑定").click()
        expect(bindings.get_by_role("button", name="停用绑定")).to_be_visible()
        assert page.evaluate("document.documentElement.scrollWidth <= innerWidth")
        page.get_by_role("button", name="退出", exact=True).click()
        expect(page.locator("#login")).to_be_visible()
        expect(bindings).to_be_empty()
        assert page.evaluate("localStorage.length === 0 && sessionStorage.length === 0")
        assert not pageerrors, pageerrors
        browser.close()


if __name__ == "__main__":
    exercise(sys.argv[1])
