package qaseed

// Account is a sign-in the UI tests can use. All fixed values live in this file.
type Account struct {
	Role     string
	Name     string
	Phone    string
	Password string // empty: customers have no password (they sign in with Google)
}

const (
	ShopMain = "Tazafy Store"
	ShopTwo  = "QA Shop Two"
)

var (
	PlatformOwner = Account{"platform owner", "Admin Tester", "9000000099", "qa-admin-pass-01"}
	PlatformAdmin = Account{"platform admin", "QA Admin", "9000000052", "qa-admin-pass-02"}
	ShopOwner     = Account{"shop owner (both shops)", "Test Owner", "9000000001", "qa-owner-pass-01"}
	ShopStaff     = Account{"shop staff (Tazafy Store)", "QA Staff", "9000000051", "qa-staff-pass-01"}
	RiderOne      = Account{"rider (online)", "Test Rider", "9000000097", "qa-rider-pass-01"}
	RiderTwo      = Account{"rider (online)", "Second Rider", "9000000098", "qa-rider-pass-02"}
	RiderOff      = Account{"rider (offline)", "Off Rider", "9000000096", "qa-rider-pass-03"}
	CustAsha      = Account{"customer (1 strike at Tazafy Store)", "Asha Customer", "9000000011", ""}
	CustRavi      = Account{"customer (blocked at Tazafy Store)", "Ravi Customer", "9000000012", ""}
)

// Accounts lists every fixture sign-in in print order.
var Accounts = []Account{PlatformOwner, PlatformAdmin, ShopOwner, ShopStaff, RiderOne, RiderTwo, RiderOff, CustAsha, CustRavi}

type product struct {
	Category, Name, Unit string
	Price                int // whole rupees
	Stock                int
}

// Products of Tazafy Store, in a stable order. Eggs is low stock, Bananas is out of stock.
var products = []product{
	{"Dairy", "Milk 1L", "1 l", 62, 40},
	{"Bakery", "Bread", "400 g", 45, 25},
	{"Dairy", "Eggs", "12 pcs", 84, 3},
	{"Fruit", "Bananas", "1 kg", 55, 0},
	{"Grocery", "Basmati Rice", "5 kg", 320, 12},
	{"Vegetables", "Tomatoes", "1 kg", 40, 30},
}

type item struct{ Product, Qty int } // Product indexes products

type address struct {
	Label, Detail string
	Lat, Lng      float64
}

var ashaAddr = address{"home", "12 Lake View Road, Indiranagar, Bengaluru", 12.9716, 77.5946}
var raviAddr = address{"work", "7 Tech Park Lane, Koramangala, Bengaluru", 12.9352, 77.6245}
