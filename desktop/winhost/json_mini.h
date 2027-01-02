#pragma once
#include <charconv>
#include <cstdint>
#include <map>
#include <stdexcept>
#include <string>
#include <string_view>
#include <variant>
#include <vector>

// UTF-8 JSON. Keep validated number lexemes to preserve numeric message IDs,
// large integers and exponents without depending on the current locale.
class Json {
public:
    using Array = std::vector<Json>;
    using Object = std::map<std::string, Json, std::less<>>;

    Json() : value_(nullptr) {}
    Json(std::nullptr_t) : Json() {}
    Json(bool b) : value_(b) {}
    Json(int n) : value_(Number{std::to_string(n)}) {}
    Json(unsigned long n) : value_(Number{std::to_string(n)}) {}
    Json(const char* s) : Json(std::string(s)) {}
    Json(std::string s) : value_(std::move(s)) {}
    Json(Array a) : value_(std::move(a)) {}
    Json(Object o) : value_(std::move(o)) {}

    bool isObject() const { return std::holds_alternative<Object>(value_); }
    bool isString() const { return std::holds_alternative<std::string>(value_); }
    bool isBool() const { return std::holds_alternative<bool>(value_); }
    bool isNumber() const { return std::holds_alternative<Number>(value_); }

    const Json& operator[](std::string_view key) const {
        if (auto o = std::get_if<Object>(&value_)) {
            auto it = o->find(key);
            if (it != o->end()) return it->second;
        }
        static const Json missing;
        return missing;
    }
    std::string_view str() const {
        if (auto p = std::get_if<std::string>(&value_)) return *p;
        return {};
    }
    bool boolean(bool fallback = false) const {
        if (auto p = std::get_if<bool>(&value_)) return *p;
        return fallback;
    }
    int integer(int fallback = 0) const {
        if (auto n = std::get_if<Number>(&value_)) {
            int out;
            const char* first = n->text.data();
            const char* last = first + n->text.size();
            auto result = std::from_chars(first, last, out);
            if (result.ec == std::errc{} && result.ptr == last) return out;
        }
        return fallback;
    }

    static Json parse(std::string_view input) {
        Parser parser{input};
        Json result = parser.read(0);
        parser.spaces();
        if (!parser.rest.empty()) invalid();
        return result;
    }
    std::string dump() const {
        std::string out;
        write(out, 0);
        return out;
    }

private:
    struct Number { std::string text; };
    std::variant<std::nullptr_t, bool, Number, std::string, Array, Object> value_;
    static constexpr unsigned maxDepth = 64;
    [[noreturn]] static void invalid() { throw std::invalid_argument("Invalid JSON"); }

    // Consume exactly one valid UTF-8 scalar, rejecting overlong encodings,
    // surrogate code points and code points beyond U+10FFFF.
    static void copyScalar(std::string_view& s, std::string& out) {
        unsigned char lead = s.front();
        size_t n = lead < 0x80 ? 1 : lead < 0xe0 ? 2 : lead < 0xf0 ? 3 : 4;
        if ((lead >= 0x80 && lead < 0xc2) || lead > 0xf4 || s.size() < n) invalid();
        for (size_t i = 1; i < n; ++i)
            if ((s[i] & 0xc0) != 0x80) invalid();
        if (n >= 3) {
            unsigned char b = s[1];
            if ((lead == 0xe0 && b < 0xa0) || (lead == 0xed && b >= 0xa0) ||
                (lead == 0xf0 && b < 0x90) || (lead == 0xf4 && b >= 0x90)) invalid();
        }
        out.append(s.data(), n);
        s.remove_prefix(n);
    }
    static void encode(uint32_t u, std::string& out) {
        if (u < 0x80) { out += char(u); return; }
        if (u < 0x800) out += char(0xc0 | (u >> 6));
        else {
            if (u < 0x10000) out += char(0xe0 | (u >> 12));
            else {
                out += char(0xf0 | (u >> 18));
                out += char(0x80 | ((u >> 12) & 63));
            }
            out += char(0x80 | ((u >> 6) & 63));
        }
        out += char(0x80 | (u & 63));
    }
    struct Parser {
        std::string_view rest;
        char peek() const { return rest.empty() ? '\0' : rest.front(); }
        char pop() {
            if (rest.empty()) invalid();
            char ch = rest.front();
            rest.remove_prefix(1);
            return ch;
        }
        bool take(char c) {
            if (peek() != c) return false;
            pop();
            return true;
        }
        void expect(char c) { if (!take(c)) invalid(); }
        void spaces() {
            while (peek() == ' ' || peek() == '\n' || peek() == '\r' || peek() == '\t') pop();
        }
        uint32_t hex4() {
            uint32_t u = 0;
            for (int i = 0; i < 4; ++i) {
                char c = pop();
                u <<= 4;
                if (c >= '0' && c <= '9') u += c - '0';
                else if (c >= 'a' && c <= 'f') u += c - 'a' + 10;
                else if (c >= 'A' && c <= 'F') u += c - 'A' + 10;
                else invalid();
            }
            return u;
        }
        std::string string() {
            expect('"');
            std::string out;
            while (!take('"')) {
                if (static_cast<unsigned char>(peek()) < 32) invalid();
                if (!take('\\')) { copyScalar(rest, out); continue; }
                char c = pop();
                switch (c) {
                case '"': case '\\': case '/': out += c; break;
                case 'b': out += '\b'; break;
                case 'f': out += '\f'; break;
                case 'n': out += '\n'; break;
                case 'r': out += '\r'; break;
                case 't': out += '\t'; break;
                case 'u': {
                    uint32_t u = hex4();
                    if (u >= 0xd800 && u <= 0xdbff) {
                        expect('\\'); expect('u');
                        uint32_t low = hex4();
                        if (low < 0xdc00 || low > 0xdfff) invalid();
                        u = 0x10000 + ((u - 0xd800) << 10) + low - 0xdc00;
                    } else if (u >= 0xdc00 && u <= 0xdfff) invalid();
                    encode(u, out);
                    break;
                }
                default: invalid();
                }
            }
            return out;
        }
        void digits() {
            if (peek() < '0' || peek() > '9') invalid();
            do { pop(); } while (peek() >= '0' && peek() <= '9');
        }
        Json read(unsigned depth) {
            if (depth > maxDepth) invalid();
            spaces();
            if (peek() == '"') return string();
            if (take('{')) {
                Object obj;
                spaces();
                if (!take('}')) {
                    do {
                        spaces();
                        auto key = string();
                        spaces(); expect(':');
                        if (!obj.emplace(std::move(key), read(depth + 1)).second) invalid();
                        spaces();
                    } while (take(','));
                    expect('}');
                }
                return obj;
            }
            if (take('[')) {
                Array arr;
                spaces();
                if (!take(']')) {
                    do {
                        arr.push_back(read(depth + 1));
                        spaces();
                    } while (take(','));
                    expect(']');
                }
                return arr;
            }
            if (rest.substr(0, 4) == "null") { rest.remove_prefix(4); return {}; }
            if (rest.substr(0, 4) == "true") { rest.remove_prefix(4); return true; }
            if (rest.substr(0, 5) == "false") { rest.remove_prefix(5); return false; }
            auto start = rest;
            take('-');
            if (!take('0')) digits();
            if (take('.')) digits();
            if (take('e') || take('E')) {
                if (!take('-')) take('+');
                digits();
            }
            Json result;
            result.value_ = Number{std::string(start.substr(0, start.size() - rest.size()))};
            return result;
        }
    };

    static void quote(std::string_view s, std::string& out) {
        constexpr char hex[] = "0123456789abcdef";
        out += '"';
        while (!s.empty()) {
            unsigned char c = s.front();
            if (c < 32) {
                out += "\\u00";
                out += hex[c >> 4];
                out += hex[c & 15];
                s.remove_prefix(1);
            } else {
                if (c == '"' || c == '\\') out += '\\';
                copyScalar(s, out);
            }
        }
        out += '"';
    }
    void write(std::string& out, unsigned depth) const {
        if (depth > maxDepth) invalid();
        if (auto s = std::get_if<std::string>(&value_)) quote(*s, out);
        else if (auto n = std::get_if<Number>(&value_)) out += n->text;
        else if (auto b = std::get_if<bool>(&value_)) out += *b ? "true" : "false";
        else if (auto a = std::get_if<Array>(&value_)) {
            out += '[';
            for (const auto& entry : *a) {
                if (&entry != &a->front()) out += ',';
                entry.write(out, depth + 1);
            }
            out += ']';
        } else if (auto o = std::get_if<Object>(&value_)) {
            out += '{';
            bool first = true;
            for (const auto& entry : *o) {
                if (!first) out += ',';
                first = false;
                quote(entry.first, out);
                out += ':';
                entry.second.write(out, depth + 1);
            }
            out += '}';
        } else out += "null";
    }
};
